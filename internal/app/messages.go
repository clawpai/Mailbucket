package app

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type ibMessage map[string]any

var codePatterns = []*regexp.Regexp{
	// Labelled-code matches only. A generic "any 4-8 chars" fallback caused
	// order IDs, dates, and unrelated words to be reported as OTPs.
	regexp.MustCompile(`(?is)(?:verification|verify|confirmation|security|one[- ]time|login|access|authorization|authentication|passcode|temporary)\s*(?:e[- ]?mail\s*)?(?:code|password|pass|token|number|otp)[^A-Za-z0-9]{0,24}([A-Za-z0-9]{4,10})`),
	regexp.MustCompile(`(?is)(?:验证码|驗證碼|确认码|確認碼|校验码|校驗碼|登录码|登入碼)[^A-Za-z0-9]{0,24}([A-Za-z0-9]{4,10})`),
	regexp.MustCompile(`(?is)(?:code|otp|pin|passcode|password|token)\s*(?:is|:|：|为|為|是)?\s*[#：:]?\s*([A-Za-z0-9]{4,10})`),
}

var codeValuePatterns = []*regexp.Regexp{
	regexp.MustCompile(`\b\d{4,10}\b`),
	regexp.MustCompile(`\b[A-Z0-9]{4,10}\b`),
}

func (a *App) authorizeAddress(w http.ResponseWriter, r *http.Request, address string) (authContext, bool) {
	ctx := a.authenticate(r)
	if ctx.mode == authNone {
		v1Error(w, http.StatusUnauthorized, "unauthorized", "unauthorized")
		return ctx, false
	}
	if ctx.mode == authTemp && ctx.address != address {
		v1Error(w, http.StatusForbidden, "forbidden", "forbidden")
		return ctx, false
	}
	if ctx.mode == authKey && !a.domainAllowed(ctx.key, address) {
		v1Error(w, http.StatusForbidden, "forbidden", "forbidden")
		return ctx, false
	}
	return ctx, true
}

func (a *App) loadMailbox(address string) []ibMessage {
	var raw []map[string]any
	status, err := a.inbucketJSON(http.MethodGet, "/api/v1/mailbox/"+url.PathEscape(localPart(address)), &raw)
	if err != nil || status < 200 || status >= 300 {
		return []ibMessage{}
	}
	out := make([]ibMessage, 0, len(raw))
	for _, item := range raw {
		out = append(out, ibMessage(item))
	}
	return out
}

func (a *App) v1ListMessages(w http.ResponseWriter, r *http.Request, address string) {
	if _, ok := a.authorizeAddress(w, r, address); !ok {
		return
	}
	messages := a.loadMailbox(address)
	sort.SliceStable(messages, func(i, j int) bool { return millis(messages[i]) > millis(messages[j]) })
	items := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		items = append(items, a.messageItem(address, message))
	}
	q := r.URL.Query()
	limit := clampInt(queryInt(q, "limit", 50), 1, 200)
	offset := queryInt(q, "offset", 0)
	if offset < 0 {
		offset = 0
	}
	seenFilter := q.Get("seen")
	since := q.Get("since")
	query := strings.ToLower(strings.TrimSpace(q.Get("q")))
	afterID := q.Get("after_id")
	hasFilter := seenFilter != "" || since != "" || query != "" || afterID != ""

	filtered := make([]map[string]any, 0, len(items))
	var sinceMillis int64
	if since != "" {
		if parsed, err := time.Parse(time.RFC3339, since); err == nil {
			sinceMillis = parsed.UnixMilli()
		}
	}
	for _, item := range items {
		seen, _ := item["seen"].(bool)
		if seenFilter == "true" && !seen {
			continue
		}
		if seenFilter == "false" && seen {
			continue
		}
		from, _ := item["from"].(map[string]any)
		if query != "" && !strings.Contains(strings.ToLower(text(item["subject"])), query) &&
			!strings.Contains(strings.ToLower(text(from["address"])), query) &&
			!strings.Contains(strings.ToLower(text(from["name"])), query) {
			continue
		}
		if sinceMillis > 0 && parseRFC3339Millis(text(item["createdAt"])) < sinceMillis {
			continue
		}
		if afterID != "" && !olderThan(text(item["id"]), afterID) {
			continue
		}
		filtered = append(filtered, item)
	}
	total := len(filtered)
	unread := 0
	for _, item := range filtered {
		if seen, _ := item["seen"].(bool); !seen {
			unread++
		}
	}
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	page := filtered[offset:end]
	data := map[string]any{"messages": page, "total": total, "unreadCount": unread}
	if hasFilter {
		nextCursor := ""
		if end < total && len(page) > 0 {
			nextCursor = text(page[len(page)-1]["id"])
		}
		data["nextCursor"] = nextCursor
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": data})
}

func (a *App) messageItem(address string, message ibMessage) map[string]any {
	id := textIDCompat(message["id"])
	seen := boolAny(message["seen"]) || a.isSeen(address, id)
	return map[string]any{
		"id": id, "inbox_id": text(message["mailbox"]), "inboxId": text(message["mailbox"]),
		"from": parseAddress(text(message["from"])), "to": parseAddressList(message["to"]),
		"subject": text(message["subject"]), "seen": seen, "size": int(number(message["size"])),
		"hasAttachments": sliceLen(message["attachments"]) > 0, "createdAt": messageRFC3339(message),
	}
}

func (a *App) messageDetail(address string, message ibMessage) map[string]any {
	item := a.messageItem(address, message)
	body, _ := message["body"].(map[string]any)
	plain := text(body["text"])
	htmlBody := text(body["html"])
	header, _ := message["header"].(map[string]any)
	messageID := firstString(header["Message-ID"])
	item["messageId"] = messageID
	item["intro"] = truncateRunes(plain, 200)
	item["text"] = plain
	if htmlBody != "" {
		item["html"] = []string{htmlBody}
	} else {
		item["html"] = []string{}
	}
	item["cc"] = []any{}
	item["bcc"] = []any{}
	if attachments, ok := message["attachments"].([]any); ok {
		item["attachments"] = attachments
	} else {
		item["attachments"] = []any{}
	}
	item["verificationCode"] = extractCode(text(message["subject"]), plain)
	return item
}

func (a *App) v1MessageNext(w http.ResponseWriter, r *http.Request) {
	address := r.URL.Query().Get("address")
	if _, ok := a.authorizeAddress(w, r, address); !ok {
		return
	}
	wait := clampInt(queryInt(r.URL.Query(), "wait", 0), 0, 30)
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	for {
		messages := a.loadMailbox(address)
		sort.SliceStable(messages, func(i, j int) bool { return millis(messages[i]) < millis(messages[j]) })
		for _, message := range messages {
			id := textIDCompat(message["id"])
			if !a.isSeen(address, id) {
				a.setSeen(address, id, true)
				writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{
					"message": a.messageDetail(address, message), "inboxAddress": address,
				}})
				return
			}
		}
		if !time.Now().Before(deadline) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		time.Sleep(time.Second)
	}
}

func (a *App) v1MessageDetail(w http.ResponseWriter, r *http.Request) {
	address := r.URL.Query().Get("address")
	if address == "" {
		v1Error(w, http.StatusBadRequest, "address required", "missing_address")
		return
	}
	if _, ok := a.authorizeAddress(w, r, address); !ok {
		return
	}
	mid := r.PathValue("mid")
	var message map[string]any
	status, err := a.inbucketJSON(http.MethodGet, "/api/v1/mailbox/"+url.PathEscape(localPart(address))+"/"+url.PathEscape(mid), &message)
	if err != nil || status == http.StatusNotFound || message == nil {
		v1Error(w, http.StatusNotFound, "message not found", "not_found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": a.messageDetail(address, ibMessage(message))})
}

func (a *App) v1MessagePatch(w http.ResponseWriter, r *http.Request) {
	address := r.URL.Query().Get("address")
	if _, ok := a.authorizeAddress(w, r, address); !ok {
		return
	}
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		v1Error(w, http.StatusBadRequest, "invalid JSON body", "bad_request")
		return
	}
	seen := true
	if value, exists := body["seen"]; exists {
		seen = boolAny(value)
	}
	a.setSeen(address, r.PathValue("mid"), seen)
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{"id": r.PathValue("mid"), "seen": seen}})
}

func (a *App) v1MessageDelete(w http.ResponseWriter, r *http.Request) {
	address := r.URL.Query().Get("address")
	if address == "" {
		v1Error(w, http.StatusBadRequest, "address required", "missing_address")
		return
	}
	if _, ok := a.authorizeAddress(w, r, address); !ok {
		return
	}
	_, _ = a.inbucketJSON(http.MethodDelete, "/api/v1/mailbox/"+url.PathEscape(localPart(address))+"/"+url.PathEscape(r.PathValue("mid")), nil)
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) v1MarkRead(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		v1Error(w, http.StatusBadRequest, "invalid JSON body", "bad_request")
		return
	}
	address := text(body["address"])
	if address == "" {
		address = r.URL.Query().Get("address")
	}
	if address == "" {
		v1Error(w, http.StatusBadRequest, "address required", "missing_address")
		return
	}
	if _, ok := a.authorizeAddress(w, r, address); !ok {
		return
	}
	messages := a.loadMailbox(address)
	updated := 0
	for _, message := range messages {
		id := textIDCompat(message["id"])
		if !a.isSeen(address, id) {
			a.setSeen(address, id, true)
			updated++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{
		"mailbox": localPart(address), "updated": updated, "alreadySeen": len(messages) - updated, "total": len(messages),
	}})
}

func (a *App) v1MessageSource(w http.ResponseWriter, r *http.Request) {
	address := r.URL.Query().Get("address")
	if address == "" {
		v1Error(w, http.StatusBadRequest, "address required", "missing_address")
		return
	}
	if _, ok := a.authorizeAddress(w, r, address); !ok {
		return
	}
	path := "/api/v1/mailbox/" + url.PathEscape(localPart(address)) + "/" + url.PathEscape(r.PathValue("mid")) + "/source"
	req, _ := http.NewRequest(http.MethodGet, strings.TrimRight(a.cfg.InbucketURL, "/")+path, nil)
	resp, err := a.client.Do(req)
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp != nil {
			_ = resp.Body.Close()
		}
		v1Error(w, http.StatusNotFound, "not found", "not_found")
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{"id": r.PathValue("mid"), "data": string(raw)}})
}

func (a *App) v1InboxDetail(w http.ResponseWriter, r *http.Request) {
	address := addressFromID(r.PathValue("iid"))
	if address == "" {
		v1Error(w, http.StatusNotFound, "inbox not found", "not_found")
		return
	}
	if _, ok := a.authorizeAddress(w, r, address); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{
		"id": r.PathValue("iid"), "address": address, "inboxType": "temp", "source": "api",
		"expiresAt": nil, "isActive": true, "messageCount": len(a.loadMailbox(address)), "createdAt": "",
	}})
}

func (a *App) v1InboxMessages(w http.ResponseWriter, r *http.Request) {
	a.v1ListMessages(w, r, r.PathValue("iid"))
}

func (a *App) v1AccountDetail(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("aid") == "me" {
		a.v1AccountMe(w, r)
		return
	}
	clone := r.Clone(r.Context())
	clone.SetPathValue("iid", r.PathValue("aid"))
	a.v1InboxDetail(w, clone)
}

func (a *App) v1AccountDelete(w http.ResponseWriter, r *http.Request) {
	address := addressFromID(r.PathValue("aid"))
	if address == "" {
		v1Error(w, http.StatusNotFound, "inbox not found", "not_found")
		return
	}
	if _, ok := a.authorizeAddress(w, r, address); !ok {
		return
	}
	_, _ = a.inbucketJSON(http.MethodDelete, "/api/v1/mailbox/"+url.PathEscape(localPart(address)), nil)
	_ = a.markMailboxDeleted(address)
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) v1TokenRefresh(w http.ResponseWriter, r *http.Request) {
	ctx := a.authenticate(r)
	if ctx.mode != authTemp {
		v1Error(w, http.StatusUnauthorized, "unauthorized", "unauthorized")
		return
	}
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		v1Error(w, http.StatusBadRequest, "invalid JSON body", "bad_request")
		return
	}
	requested := text(body["address"])
	if requested != "" && requested != ctx.address {
		v1Error(w, http.StatusUnauthorized, "unauthorized", "unauthorized")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{
		"id": ctx.address, "address": ctx.address, "token": a.tempToken(ctx.address),
	}})
}

func (a *App) isSeen(address, id string) bool {
	a.seenMu.RLock()
	defer a.seenMu.RUnlock()
	_, ok := a.seen[address][id]
	return ok
}

func (a *App) setSeen(address, id string, seen bool) {
	a.seenMu.Lock()
	defer a.seenMu.Unlock()
	set := a.seen[address]
	if set == nil {
		set = make(map[string]struct{})
		a.seen[address] = set
	}
	if seen {
		set[id] = struct{}{}
	} else {
		delete(set, id)
	}
}

func addressFromID(id string) string {
	if id == "" {
		return ""
	}
	decoded, err := hex.DecodeString(id)
	if err == nil {
		candidate := string(decoded)
		if strings.Contains(candidate, "@") {
			return candidate
		}
	}
	return id
}

func parseAddress(value string) map[string]any {
	parsed, err := mail.ParseAddress(value)
	if err != nil {
		return map[string]any{"name": "", "address": strings.TrimSpace(value)}
	}
	return map[string]any{"name": parsed.Name, "address": parsed.Address}
}

func parseAddressList(value any) []map[string]any {
	out := []map[string]any{}
	switch xs := value.(type) {
	case []any:
		for _, x := range xs {
			out = append(out, parseAddress(text(x)))
		}
	case []string:
		for _, x := range xs {
			out = append(out, parseAddress(x))
		}
	case string:
		out = append(out, parseAddress(xs))
	}
	return out
}

func extractCode(subject, body string) any {
	// Prefer the subject and then plain text, but also normalize HTML entities
	// and line breaks before matching. Do not use a bare "any 4-8 chars" fallback:
	// that was the source of false positives such as order IDs and dates.
	for _, source := range []string{subject, body} {
		for _, pattern := range codePatterns {
			found := pattern.FindStringSubmatch(source)
			for i := 1; i < len(found); i++ {
				if code := normalizeCodeCandidate(found[i]); code != "" {
					return code
				}
			}
		}
	}
	return nil
}

func normalizeCodeCandidate(value string) string {
	value = strings.TrimSpace(value)
	if len(value) < 4 || len(value) > 10 {
		return ""
	}
	for _, pattern := range codeValuePatterns {
		if pattern.MatchString(value) {
			return value
		}
	}
	return ""
}

func textIDCompat(value any) string {
	switch x := value.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return fmt.Sprint(value)
	}
}

func millis(message ibMessage) int64 {
	return int64(number(message["posix-millis"]))
}

func messageRFC3339(message ibMessage) string {
	if ms := millis(message); ms > 0 {
		return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)
	}
	return text(message["date"])
}

func parseRFC3339Millis(value string) int64 {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return 0
	}
	return parsed.UnixMilli()
}

func olderThan(id, after string) bool {
	a, errA := strconv.ParseInt(id, 10, 64)
	b, errB := strconv.ParseInt(after, 10, 64)
	if errA == nil && errB == nil {
		return a < b
	}
	return id != after
}

func queryInt(values url.Values, key string, fallback int) int {
	if values.Get(key) == "" {
		return fallback
	}
	value, err := strconv.Atoi(values.Get(key))
	if err != nil {
		return fallback
	}
	return value
}

func clampInt(value, minimum, maximum int) int {
	if value < minimum {
		return minimum
	}
	if value > maximum {
		return maximum
	}
	return value
}

func boolAny(value any) bool {
	switch x := value.(type) {
	case bool:
		return x
	case string:
		parsed, _ := strconv.ParseBool(x)
		return parsed
	default:
		return false
	}
}

func firstString(value any) string {
	switch xs := value.(type) {
	case []any:
		if len(xs) > 0 {
			return text(xs[0])
		}
	case []string:
		if len(xs) > 0 {
			return xs[0]
		}
	case string:
		return xs
	}
	return ""
}

func sliceLen(value any) int {
	switch xs := value.(type) {
	case []any:
		return len(xs)
	case []string:
		return len(xs)
	default:
		return 0
	}
}

var _ = errors.Is
