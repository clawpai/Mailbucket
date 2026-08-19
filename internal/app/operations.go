package app

import (
	"container/heap"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

func defaultStats() map[string]any {
	return map[string]any{
		"started_at":          time.Now().Format("2006-01-02 15:04:05"),
		"v1_accounts_created": float64(0), "api_calls": float64(0),
		"mails_observed": float64(0), "audit_queries": float64(0), "mails_sent": float64(0),
	}
}

func (a *App) loadState() {
	var stats map[string]any
	if readJSON(a.cfg.StatsFile, &stats) == nil {
		for key, value := range stats {
			a.stats[key] = value
		}
	}
	var usage map[string]usageRow
	if readJSON(a.cfg.UsageFile, &usage) == nil {
		for key, value := range usage {
			a.usage[key] = value
		}
	}
}

// Handler wraps the router with the legacy global API-call counter.
func (a *App) countedHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/") || strings.HasPrefix(r.URL.Path, "/api/") ||
			strings.HasPrefix(r.URL.Path, "/send") || r.URL.Path == "/health" {
			a.bumpStat("api_calls", 1)
		}
		a.mux.ServeHTTP(w, r)
	})
}

func (a *App) bumpStat(key string, delta float64) {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	a.stats[key] = number(a.stats[key]) + delta
}

func (a *App) recordUsage(key, ip string) {
	if key == "" {
		return
	}
	hash := usageHash(key)
	a.stateMu.Lock()
	row := a.usage[hash]
	row.Count++
	row.LastUsedAt = time.Now().Format("2006-01-02 15:04:05")
	row.LastIP = ip
	a.usage[hash] = row
	a.stateMu.Unlock()
}

func clientIP(r *http.Request) string {
	if ip := r.Header.Get("X-Real-IP"); ip != "" {
		return ip
	}
	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		return strings.TrimSpace(strings.Split(forwarded, ",")[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func (a *App) statsSnapshot() map[string]any {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	out := make(map[string]any, len(a.stats)+1)
	for key, value := range a.stats {
		out[key] = value
	}
	return out
}

func (a *App) usageSnapshot() map[string]usageRow {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	out := make(map[string]usageRow, len(a.usage))
	for key, value := range a.usage {
		out[key] = value
	}
	return out
}

// Flush atomically persists mutable counters. It is called by the periodic job
// and by graceful shutdown before process exit.
func (a *App) Flush() error {
	stats := a.statsSnapshot()
	stats["saved_at"] = time.Now().Format("2006-01-02 15:04:05")
	usage := a.usageSnapshot()
	if err := atomicWriteJSON(a.cfg.StatsFile, stats, 0o600); err != nil {
		return fmt.Errorf("flush stats: %w", err)
	}
	if err := atomicWriteJSON(a.cfg.UsageFile, usage, 0o600); err != nil {
		return fmt.Errorf("flush usage: %w", err)
	}
	return nil
}

func (a *App) startJobs() {
	a.jobsWG.Add(3)
	go func() {
		defer a.jobsWG.Done()
		flushTicker := time.NewTicker(30 * time.Second)
		healthTicker := time.NewTicker(24 * time.Hour)
		defer flushTicker.Stop()
		defer healthTicker.Stop()
		for {
			select {
			case <-flushTicker.C:
				_ = a.Flush()
			case <-healthTicker.C:
				_, _ = a.runHealthCheck()
			case <-a.stopCh:
				return
			}
		}
	}()
	go func() {
		defer a.jobsWG.Done()
		for {
			interval := 15 * time.Second
			webhooks := a.loadWebhooks()
			a.mu.RLock()
			watchCount := len(a.watched)
			a.mu.RUnlock()
			for _, webhook := range webhooks {
				if webhook.Enabled && eventEnabled(webhook.Events, "message.received") && watchCount > 0 {
					interval = 3 * time.Second
					_ = a.runWebhookCycle()
					break
				}
			}
			select {
			case <-time.After(interval):
			case <-a.stopCh:
				return
			}
		}
	}()
	go func() {
		defer a.jobsWG.Done()
		ticker := time.NewTicker(45 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_, _ = a.scanHistory()
			case <-a.stopCh:
				return
			}
		}
	}()
}

func (a *App) Close() error {
	a.stopOnce.Do(func() { close(a.stopCh) })
	a.jobsWG.Wait()
	return a.Flush()
}

// SetMXLookupForTest injects deterministic DNS behavior for contract tests.
func (a *App) SetMXLookupForTest(fn func(string) ([]string, error)) {
	a.mxMu.Lock()
	defer a.mxMu.Unlock()
	a.mxLookup = fn
}

func netMXLookup(domain string) ([]string, error) {
	rows, err := net.LookupMX(domain)
	if err == nil && len(rows) > 0 {
		out := make([]string, 0, len(rows))
		for _, row := range rows {
			out = append(out, fmt.Sprintf("%d %s", row.Pref, row.Host))
		}
		sort.Strings(out)
		return out, nil
	}
	// Go 标准库对通配查询（"*.domain"）常失败；回退系统 dig（与旧 Python 行为一致）
	out, digErr := digMXLookup(domain)
	if digErr == nil && len(out) > 0 {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if digErr != nil {
		return nil, digErr
	}
	return nil, fmt.Errorf("no MX records for %s", domain)
}

func digMXLookup(domain string) ([]string, error) {
	cmd := exec.Command("dig", "+short", "MX", domain)
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, 4)
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			out = append(out, fields[0]+" "+fields[1])
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no MX records for %s", domain)
	}
	sort.Strings(out)
	return out, nil
}

func (a *App) lookupMX(domain string) ([]string, error) {
	a.mxMu.RLock()
	fn := a.mxLookup
	a.mxMu.RUnlock()
	return fn(domain)
}

func (a *App) loadHealthDocument() map[string]any {
	out := map[string]any{"checked_at": "", "results": map[string]any{}}
	var saved map[string]any
	if readJSON(a.cfg.HealthFile, &saved) == nil {
		for key, value := range saved {
			out[key] = value
		}
	}
	return out
}

func (a *App) runHealthCheck() ([]map[string]any, error) {
	meta, err := a.loadDomainMeta()
	if err != nil {
		return nil, err
	}
	domains := stringSlice(meta["domains"])
	previous := a.loadHealthDocument()
	previousRows, _ := previous["results"].(map[string]any)
	if previousRows == nil {
		previousRows = map[string]any{}
	}

	type result struct {
		domain string
		row    map[string]any
	}
	jobs := make(chan string)
	results := make(chan result, len(domains))
	workers := 8
	if len(domains) < workers {
		workers = len(domains)
	}
	if workers < 1 {
		workers = 1
	}
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for domain := range jobs {
				mx, mxErr := a.lookupMX(domain)
				wild, wildErr := a.lookupMX("*." + domain)
				if (mxErr != nil || len(mx) == 0) || (wildErr != nil || len(wild) == 0) {
					if old, ok := previousRows[domain].(map[string]any); ok {
						copy := make(map[string]any, len(old))
						for key, value := range old {
							copy[key] = value
						}
						results <- result{domain: domain, row: copy}
						continue
					}
				}
				mxText := strings.Join(mx, " | ")
				wildText := strings.Join(wild, " | ")
				mxOK := strings.Contains(strings.ToLower(mxText), strings.ToLower(a.cfg.MailHost))
				wildOK := strings.Contains(strings.ToLower(wildText), strings.ToLower(a.cfg.MailHost))
				results <- result{domain: domain, row: map[string]any{
					"domain": domain, "mx": mxText, "wildcard_mx": wildText,
					"mx_ok": mxOK, "wild_ok": wildOK, "valid": mxOK && wildOK,
				}}
			}
		}()
	}
	go func() {
		for _, domain := range domains {
			jobs <- domain
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()

	rowsByDomain := make(map[string]map[string]any, len(domains))
	for item := range results {
		rowsByDomain[item.domain] = item.row
	}
	persistRows := make(map[string]any, len(rowsByDomain))
	ordered := make([]map[string]any, 0, len(domains))
	for _, domain := range domains {
		row := rowsByDomain[domain]
		persistRows[domain] = row
		ordered = append(ordered, row)
	}
	doc := map[string]any{"checked_at": time.Now().Format("2006-01-02 15:04:05"), "results": persistRows}
	if err := atomicWriteJSON(a.cfg.HealthFile, doc, 0o600); err != nil {
		return nil, err
	}
	return ordered, nil
}

func (a *App) auditHealth(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	rows, err := a.runHealthCheck()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "健康检测失败"})
		return
	}
	meta, _ := a.loadDomainMeta()
	enabled := stringSet(stringSlice(meta["enabled"]))
	if _, exists := meta["enabled"]; !exists {
		enabled = stringSet(stringSlice(meta["domains"]))
	}
	sending := stringSet(stringSlice(meta["sending"]))
	for _, row := range rows {
		domain := text(row["domain"])
		row["enabled"] = hasString(enabled, domain)
		row["sending"] = hasString(sending, domain)
	}
	checked := ""
	var saved map[string]any
	if readJSON(a.cfg.HealthFile, &saved) == nil {
		checked = text(saved["checked_at"])
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": rows, "checked_at": checked})
}

func (a *App) auditMailbox(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	messages := a.loadMailbox(r.PathValue("name"))
	a.bumpStat("audit_queries", 1)
	a.bumpStat("mails_observed", float64(len(messages)))
	rows := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		rows = append(rows, map[string]any(message))
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": rows})
}

type recentCandidate struct {
	mtime time.Time
	path  string
	size  int64
}

type recentHeap []recentCandidate

func (h recentHeap) Len() int           { return len(h) }
func (h recentHeap) Less(i, j int) bool { return h[i].mtime.Before(h[j].mtime) }
func (h recentHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *recentHeap) Push(x any)        { *h = append(*h, x.(recentCandidate)) }
func (h *recentHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}

func (a *App) recentFiles(limit int) []recentCandidate {
	h := &recentHeap{}
	heap.Init(h)
	_ = filepath.WalkDir(a.cfg.MailDataBase, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry == nil || entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".raw") {
			return nil
		}
		info, statErr := entry.Info()
		if statErr != nil {
			return nil
		}
		candidate := recentCandidate{mtime: info.ModTime(), path: path, size: info.Size()}
		if h.Len() < limit {
			heap.Push(h, candidate)
		} else if candidate.mtime.After((*h)[0].mtime) {
			heap.Pop(h)
			heap.Push(h, candidate)
		}
		return nil
	})
	out := make([]recentCandidate, h.Len())
	for i := len(out) - 1; i >= 0; i-- {
		out[i] = heap.Pop(h).(recentCandidate)
	}
	return out
}

type parsedRawMail struct {
	From, To, Subject, Date, Text, HTML string
}

func parseRawMail(path string, full bool) (parsedRawMail, error) {
	file, err := os.Open(path)
	if err != nil {
		return parsedRawMail{}, err
	}
	defer file.Close()
	var reader io.Reader = file
	if !full {
		reader = io.LimitReader(file, 32<<10)
	}
	message, err := mail.ReadMessage(reader)
	if err != nil {
		return parsedRawMail{}, err
	}
	decoder := &mime.WordDecoder{}
	decodeHeader := func(value string) string {
		decoded, decodeErr := decoder.DecodeHeader(value)
		if decodeErr != nil {
			return value
		}
		return decoded
	}
	from := parseAddress(message.Header.Get("From"))["address"].(string)
	to := parseAddress(message.Header.Get("To"))["address"].(string)
	parsed := parsedRawMail{From: from, To: to, Subject: decodeHeader(message.Header.Get("Subject")), Date: message.Header.Get("Date")}
	if !full {
		return parsed, nil
	}
	contentType := message.Header.Get("Content-Type")
	mediaType, params, _ := mime.ParseMediaType(contentType)
	if strings.HasPrefix(mediaType, "multipart/") && params["boundary"] != "" {
		mr := multipart.NewReader(message.Body, params["boundary"])
		for {
			part, nextErr := mr.NextPart()
			if errors.Is(nextErr, io.EOF) {
				break
			}
			if nextErr != nil {
				break
			}
			body, _ := decodeMailBody(part.Header, io.LimitReader(part, 16<<20))
			partType, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
			switch partType {
			case "text/plain":
				if parsed.Text == "" {
					parsed.Text = body
				}
			case "text/html":
				if parsed.HTML == "" {
					parsed.HTML = body
				}
			}
			_ = part.Close()
		}
	} else {
		body, _ := decodeMailBody(message.Header, io.LimitReader(message.Body, 16<<20))
		if mediaType == "text/html" {
			parsed.HTML = body
		} else {
			parsed.Text = body
		}
	}
	if parsed.Text == "" && parsed.HTML != "" {
		parsed.Text = htmlTags.ReplaceAllString(parsed.HTML, " ")
	}
	parsed.Text = truncateRunes(parsed.Text, 8000)
	parsed.HTML = truncateRunes(parsed.HTML, 16000)
	return parsed, nil
}

var htmlTags = regexpMustCompile(`<[^>]+>`)

func regexpMustCompile(pattern string) *regexp.Regexp { return regexp.MustCompile(pattern) }

const maxParsedBodyBytes = 256 << 10

func decodeMailBody(header interface{ Get(string) string }, reader io.Reader) (string, error) {
	encoding := strings.ToLower(strings.TrimSpace(header.Get("Content-Transfer-Encoding")))
	switch encoding {
	case "base64":
		reader = base64.NewDecoder(base64.StdEncoding, reader)
	case "quoted-printable":
		reader = quotedprintable.NewReader(reader)
	}
	body, err := io.ReadAll(io.LimitReader(reader, maxParsedBodyBytes+1))
	if len(body) > maxParsedBodyBytes {
		body = body[:maxParsedBodyBytes]
		return string(body), fmt.Errorf("mail body truncated")
	}
	return string(body), err
}

func isBounce(from, subject string) bool {
	from = strings.ToLower(from)
	subject = strings.ToLower(subject)
	for _, marker := range []string{"postmaster", "mailer-daemon", "mail delivery system"} {
		if strings.Contains(from, marker) {
			return true
		}
	}
	for _, marker := range []string{"delivery report", "delivery status", "undelivered", "mail delivery failed", "returned mail"} {
		if strings.Contains(subject, marker) {
			return true
		}
	}
	return false
}

func (a *App) auditRecent(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, true) {
		return
	}
	rows := a.recentHistoryRows()
	if len(rows) == 0 {
		state := a.loadHistoryState()
		settings := a.loadHistorySettings()
		if settings.Enabled && state.LastScanAt != "" {
			writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{"mails": rows, "count": len(rows)}})
			return
		}
		rows = make([]map[string]any, 0, 40)
		for _, candidate := range a.recentFiles(60) {
			parsed, err := parseRawMail(candidate.path, false)
			if err != nil || isBounce(parsed.From, parsed.Subject) {
				continue
			}
			rows = append(rows, map[string]any{
				"type": "in", "mtime": candidate.mtime.Format("01-02 15:04:05"),
				"direction": "in", "from": parsed.From, "to": parsed.To, "subject": parsed.Subject,
				"date": parsed.Date, "size": candidate.size, "path": candidate.path,
			})
			if len(rows) >= 20 {
				break
			}
		}
		for _, entry := range a.loadSendLog() {
			rows = append(rows, map[string]any{
				"type": "out", "direction": "out", "mtime": entry.Time, "from": entry.From, "to": entry.To,
				"subject": entry.Subject, "date": "", "size": 0, "path": "", "status": entry.Status,
			})
		}
		sort.SliceStable(rows, func(i, j int) bool { return text(rows[i]["mtime"]) > text(rows[j]["mtime"]) })
		if len(rows) > 20 {
			rows = rows[:20]
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{"mails": rows, "count": len(rows)}})
}

func (a *App) auditRecentMessageRaw(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, true) {
		return
	}
	path := r.URL.Query().Get("path")
	base, _ := filepath.Abs(a.cfg.MailDataBase)
	real, err := filepath.Abs(path)
	if err != nil || filepath.Ext(real) != ".raw" || (real != base && !strings.HasPrefix(real, base+string(os.PathSeparator))) {
		v1Error(w, http.StatusBadRequest, "invalid path", "bad_request")
		return
	}
	info, err := os.Lstat(real)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		v1Error(w, http.StatusNotFound, "邮件不存在或已清理", "not_found")
		return
	}
	file, err := os.Open(real)
	if err != nil {
		v1Error(w, http.StatusNotFound, "邮件不存在或已清理", "not_found")
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", "message/rfc822")
	w.Header().Set("Content-Disposition", `inline; filename="message.eml"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.CopyN(w, file, 32<<20)
}

func (a *App) auditRecentMessage(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, true) {
		return
	}
	if r.URL.Query().Get("history_id") != "" {
		clone := r.Clone(r.Context())
		clone.SetPathValue("id", r.URL.Query().Get("history_id"))
		a.historyMessageDetail(w, clone)
		return
	}
	requested := r.URL.Query().Get("path")
	base, _ := filepath.Abs(a.cfg.MailDataBase)
	real, err := filepath.Abs(requested)
	if err != nil || filepath.Ext(real) != ".raw" || (real != base && !strings.HasPrefix(real, base+string(os.PathSeparator))) {
		v1Error(w, http.StatusBadRequest, "invalid path", "bad_request")
		return
	}
	parsed, err := parseRawMail(real, true)
	if err != nil {
		v1Error(w, http.StatusNotFound, "邮件不存在或已清理", "not_found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{
		"from": parsed.From, "to": parsed.To, "subject": parsed.Subject, "date": parsed.Date,
		"text": parsed.Text, "html": parsed.HTML, "verificationCode": extractCode(parsed.Subject, parsed.Text),
	}})
}
