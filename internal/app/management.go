package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type usageRow struct {
	LastUsedAt string `json:"last_used_at"`
	LastIP     string `json:"last_ip"`
	Count      int64  `json:"count"`
}

func (a *App) requireMaster(w http.ResponseWriter, r *http.Request, v1 bool) bool {
	ctx := a.authenticate(r)
	if ctx.mode != authKey || !ctx.master {
		if v1 {
			v1Error(w, http.StatusUnauthorized, "需要主密码", "unauthorized")
		} else {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "需要主密码"})
		}
		return false
	}
	return true
}

func (a *App) saveKeys(keys []Key) error {
	return atomicWriteJSON(a.cfg.KeysFile, keysDocument{Keys: keys}, 0o600)
}

func usageHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:12]
}

func (a *App) loadUsage() map[string]usageRow {
	return a.usageSnapshot()
}

func keyPayload(key Key, usage *usageRow) map[string]any {
	out := map[string]any{
		"id": key.ID, "name": key.Name, "value": key.Value, "created": key.Created,
		"domains": key.Domains, "expires_at": key.ExpiresAt,
		"last_used_at": "", "last_ip": "", "calls": int64(0),
	}
	if usage != nil {
		out["last_used_at"] = usage.LastUsedAt
		out["last_ip"] = usage.LastIP
		out["calls"] = usage.Count
	}
	return out
}

func (a *App) listKeys(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	keys := a.loadKeys()
	usage := a.loadUsage()
	rows := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		u, ok := usage[usageHash(key.Value)]
		if ok {
			rows = append(rows, keyPayload(key, &u))
		} else {
			rows = append(rows, keyPayload(key, nil))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "keys": rows, "count": len(rows)})
}

func (a *App) createKey(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	name := text(body["name"])
	if name == "" {
		name = "key"
	}
	name = truncateRunes(name, 32)
	domains := parseDomainList(body["domains"])
	var expiresAt *float64
	if days := int(number(body["expires_days"])); days != 0 {
		value := float64(time.Now().Add(time.Duration(days) * 24 * time.Hour).Unix())
		expiresAt = &value
	}
	key := Key{
		ID: randomHex(6), Name: name, Value: "k_" + randomAlphaNum(32),
		Created: time.Now().Format("2006-01-02 15:04"), Domains: domains, ExpiresAt: expiresAt,
	}
	keys := a.loadKeys()
	keys = append(keys, key)
	if err := a.saveKeys(keys); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存 key 失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "key": keyPayload(key, nil)})
}

func (a *App) updateKey(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	kid := r.PathValue("kid")
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	keys := a.loadKeys()
	for i := range keys {
		if keys[i].ID != kid {
			continue
		}
		if _, ok := body["name"]; ok && text(body["name"]) != "" {
			keys[i].Name = truncateRunes(text(body["name"]), 32)
		}
		if boolValue(body["reset"]) {
			keys[i].Value = "k_" + randomAlphaNum(32)
		}
		if _, ok := body["domains"]; ok {
			keys[i].Domains = parseDomainList(body["domains"])
		}
		if _, ok := body["expires_days"]; ok {
			days := int(number(body["expires_days"]))
			if days == 0 {
				keys[i].ExpiresAt = nil
			} else {
				value := float64(time.Now().Add(time.Duration(days) * 24 * time.Hour).Unix())
				keys[i].ExpiresAt = &value
			}
		}
		if err := a.saveKeys(keys); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存 key 失败"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "key": keyPayload(keys[i], nil)})
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "key 不存在"})
}

func (a *App) deleteKey(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	kid := r.PathValue("kid")
	old := a.loadKeys()
	keys := make([]Key, 0, len(old))
	for _, key := range old {
		if key.ID != kid {
			keys = append(keys, key)
		}
	}
	if err := a.saveKeys(keys); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存 key 失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) apiDomainsStatus(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	meta, err := a.loadDomainMeta()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "domains unavailable"})
		return
	}
	all := stringSlice(meta["domains"])
	enabledRaw, exists := meta["enabled"]
	enabled := all
	if exists {
		enabled = stringSlice(enabledRaw)
	}
	enabledSet := stringSet(enabled)
	sendingSet := stringSet(stringSlice(meta["sending"]))
	_, health, _ := a.activeDomains()
	rows := make([]map[string]any, 0, len(all))
	for _, domain := range all {
		row := map[string]any{
			"domain": domain, "enabled": hasString(enabledSet, domain), "sending": hasString(sendingSet, domain),
			"valid": nil, "mx_ok": nil, "wild_ok": nil, "mx": "", "wildcard_mx": "", "pending": true,
		}
		if h, ok := health[domain]; ok {
			for _, field := range []string{"valid", "mx_ok", "wild_ok", "mx", "wildcard_mx"} {
				row[field] = h[field]
			}
			delete(row, "pending")
		}
		rows = append(rows, row)
	}
	checkedAt := ""
	var doc map[string]any
	if readJSON(a.cfg.HealthFile, &doc) == nil {
		checkedAt = text(doc["checked_at"])
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": rows, "checked_at": checkedAt})
}

func (a *App) apiDomainToggle(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	domain := strings.ToLower(strings.TrimSpace(r.PathValue("domain")))
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	meta, err := a.loadDomainMeta()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "domains unavailable"})
		return
	}
	all := stringSlice(meta["domains"])
	if !containsString(all, domain) {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "域名不在列表中: " + domain})
		return
	}
	_, hasEnabled := body["enabled"]
	_, hasSending := body["sending"]
	if !hasEnabled && !hasSending {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少参数（enabled 或 sending）"})
		return
	}

	enabled := stringSet(stringSlice(meta["enabled"]))
	if _, exists := meta["enabled"]; !exists {
		enabled = stringSet(all)
	}
	sending := stringSet(stringSlice(meta["sending"]))
	if hasEnabled {
		if boolValue(body["enabled"]) {
			enabled[domain] = struct{}{}
		} else {
			delete(enabled, domain)
			delete(sending, domain)
		}
	}
	if hasSending {
		if boolValue(body["sending"]) {
			sending[domain] = struct{}{}
			enabled[domain] = struct{}{}
		} else {
			delete(sending, domain)
		}
	}
	meta["enabled"] = sortedStrings(enabled)
	meta["sending"] = sortedStrings(sending)
	if err := atomicWriteJSON(a.cfg.DomainsFile, meta, 0o600); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存域名失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
		"domain": domain, "enabled": hasString(enabled, domain), "sending": hasString(sending, domain), "domains": all,
	}})
}

func (a *App) apiDomainDelete(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	domain := strings.ToLower(strings.TrimSpace(r.PathValue("domain")))
	meta, err := a.loadDomainMeta()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "domains unavailable"})
		return
	}
	all := stringSlice(meta["domains"])
	if !containsString(all, domain) {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "域名不在列表中: " + domain})
		return
	}
	_ = copyFile(a.cfg.DomainsFile, a.cfg.DomainsFile+".bak_"+time.Now().Format("20060102150405"), 0o600)
	all = removeDomain(all, domain)
	meta["domains"] = all
	if _, exists := meta["enabled"]; exists {
		meta["enabled"] = removeDomain(stringSlice(meta["enabled"]), domain)
	}
	if _, exists := meta["sending"]; exists {
		meta["sending"] = removeDomain(stringSlice(meta["sending"]), domain)
	}
	if err := atomicWriteJSON(a.cfg.DomainsFile, meta, 0o600); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存域名失败"})
		return
	}
	keys := a.loadKeys()
	changed := false
	for i := range keys {
		filtered := removeDomain(keys[i].Domains, domain)
		if len(filtered) != len(keys[i].Domains) {
			keys[i].Domains = filtered
			changed = true
		}
	}
	if changed {
		_ = a.saveKeys(keys)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"removed": domain, "domains": all}})
}

func (a *App) auditOverview(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	meta, _ := a.loadDomainMeta()
	stats := a.statsSnapshot()
	keys := a.loadKeys()
	usage := a.loadUsage()
	keyRows := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		u := usage[usageHash(key.Value)]
		keyRows = append(keyRows, map[string]any{
			"id": key.ID, "name": key.Name, "created": key.Created,
			"last_used_at": u.LastUsedAt, "calls": u.Count,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
		"domains": stringSlice(meta["domains"]),
		"keys":    map[string]any{"count": len(keys), "list": keyRows},
		"stats": map[string]any{
			"started_at": stats["started_at"], "v1_accounts_created": number(stats["v1_accounts_created"]),
			"api_calls": number(stats["api_calls"]), "mails_observed": number(stats["mails_observed"]),
			"audit_queries": number(stats["audit_queries"]), "mails_sent": number(stats["mails_sent"]),
		},
		"system": sysInfo(), "serverTime": time.Now().Format("2006-01-02 15:04:05"),
	}})
}

func (a *App) v1Plans(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": []any{}})
}
func (a *App) v1Pricing(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{}})
}
func (a *App) v1DomainReward(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{"enabled": false}})
}
func (a *App) v1Stats(w http.ResponseWriter, _ *http.Request) {
	stats := a.statsSnapshot()
	meta, _ := a.loadDomainMeta()
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{
		"mailboxes": number(stats["v1_accounts_created"]), "messages": number(stats["mails_observed"]),
		"domains": len(stringSlice(meta["domains"])),
	}})
}
func (a *App) v1LLMSText(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "# Mailbucket API\n> Base URL: https://mail.example.com/v1\n\n## Authentication\n- X-API-Key\n- Authorization: Bearer ***")
}
func (a *App) v1OpenAPIJSON(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"openapi": "3.1.0", "info": map[string]any{"title": "邮局 Mail API", "version": "1.0.0"},
		"servers": []map[string]any{{"url": "https://mail.example.com/v1"}},
		"paths":   map[string]any{"/v1/accounts": map[string]any{"post": map[string]any{"summary": "create temp inbox"}}},
	})
}
func (a *App) v1ErrorCodes(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{"codes": []string{
		"unauthorized", "forbidden", "not_found", "bad_domain", "bad_local", "bad_subdomain",
		"missing_address", "no_domains", "quota_exhausted", "method_not_allowed",
	}}})
}
func (a *App) v1OpenAPIYAML(w http.ResponseWriter, _ *http.Request) {
	b, err := os.ReadFile(a.cfg.OpenAPIFile)
	if err != nil {
		v1Error(w, http.StatusNotFound, "not found", "not_found")
		return
	}
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func parseDomainList(v any) []string {
	var parts []string
	switch x := v.(type) {
	case string:
		parts = strings.Split(x, ",")
	case []any:
		for _, item := range x {
			parts = append(parts, text(item))
		}
	}
	out := make([]string, 0, len(parts))
	seen := map[string]struct{}{}
	for _, raw := range parts {
		domain := strings.ToLower(strings.TrimSpace(raw))
		if domain == "" {
			continue
		}
		if _, ok := seen[domain]; ok {
			continue
		}
		seen[domain] = struct{}{}
		out = append(out, domain)
	}
	return out
}

func boolValue(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		b, _ := strconv.ParseBool(x)
		return b
	default:
		return false
	}
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func randomHex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func randomAlphaNum(n int) string { return randomString(n) }

func hasString(set map[string]struct{}, value string) bool {
	_, ok := set[value]
	return ok
}
func containsString(values []string, value string) bool {
	for _, x := range values {
		if x == value {
			return true
		}
	}
	return false
}
func removeDomain(values []string, domain string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == domain || strings.HasSuffix(value, "."+domain) {
			continue
		}
		out = append(out, value)
	}
	return out
}

func atomicWriteJSON(path string, value any, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o600
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := file.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err = file.Chmod(mode); err != nil {
		_ = file.Close()
		return err
	}
	enc := json.NewEncoder(file)
	enc.SetIndent("", " ")
	enc.SetEscapeHTML(false)
	if err = enc.Encode(value); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(tmpPath, path); err != nil {
		return err
	}
	if dir, openErr := os.Open(filepath.Dir(path)); openErr == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return os.Chmod(path, mode)
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, cpErr := io.Copy(out, in)
	if cpErr == nil {
		cpErr = out.Sync()
	}
	closeErr := out.Close()
	if cpErr != nil {
		return cpErr
	}
	return closeErr
}

func sysInfo() map[string]any {
	info := map[string]any{
		"uptime_s": 0, "load": []float64{0, 0, 0},
		"mem":  map[string]any{"total_mb": 0, "available_mb": 0},
		"disk": map[string]any{"total_gb": 0.0, "free_gb": 0.0}, "tz": time.Now().Format("MST"),
		"go": runtime.Version(),
	}
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		fields := strings.Fields(string(b))
		if len(fields) > 0 {
			f, _ := strconv.ParseFloat(fields[0], 64)
			info["uptime_s"] = int64(f + 0.5)
		}
	}
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(b))
		loads := []float64{0, 0, 0}
		for i := 0; i < len(loads) && i < len(fields); i++ {
			loads[i], _ = strconv.ParseFloat(fields[i], 64)
		}
		info["load"] = loads
	}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		mem := info["mem"].(map[string]any)
		for _, line := range strings.Split(string(b), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			value, _ := strconv.ParseInt(fields[1], 10, 64)
			switch strings.TrimSuffix(fields[0], ":") {
			case "MemTotal":
				mem["total_mb"] = value / 1024
			case "MemAvailable":
				mem["available_mb"] = value / 1024
			}
		}
	}
	var st syscall.Statfs_t
	if syscall.Statfs("/", &st) == nil {
		info["disk"] = map[string]any{
			"total_gb": float64(st.Blocks*uint64(st.Bsize)) / (1 << 30),
			"free_gb":  float64(st.Bavail*uint64(st.Bsize)) / (1 << 30),
		}
	}
	return info
}

// Keep deterministic output for any code paths that construct unordered sets.
func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

var _ = fmt.Sprintf
