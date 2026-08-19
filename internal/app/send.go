package app

import (
	"bufio"
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-msgauth/dkim"
)

type SendLogEntry struct {
	Time    string `json:"time"`
	From    string `json:"from"`
	To      string `json:"to"`
	Subject string `json:"subject"`
	Status  string `json:"status"`
}

type sendLogDocument struct {
	Log []SendLogEntry `json:"log"`
}

func (a *App) loadSendLog() []SendLogEntry {
	a.sendMu.RLock()
	defer a.sendMu.RUnlock()
	var doc sendLogDocument
	if readJSON(a.cfg.SendLogFile, &doc) != nil {
		return []SendLogEntry{}
	}
	return doc.Log
}

func (a *App) appendSendLog(entry SendLogEntry) error {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	var doc sendLogDocument
	_ = readJSON(a.cfg.SendLogFile, &doc)
	doc.Log = append(doc.Log, entry)
	if len(doc.Log) > 50 {
		doc.Log = doc.Log[len(doc.Log)-50:]
	}
	err := atomicWriteJSON(a.cfg.SendLogFile, doc, 0o600)
	if err == nil {
		classification, isTest := classifyHistory(entry.From, entry.To, entry.Subject)
		_ = a.recordHistoryEvent(HistoryEvent{
			ID:             historyID("out_", strings.Join([]string{entry.Time, entry.From, entry.To, entry.Subject, entry.Status}, "\x00")),
			Direction:      "out",
			Source:         "send",
			ObservedAt:     historyTimestamp(),
			From:           entry.From,
			To:             entry.To,
			Subject:        entry.Subject,
			Status:         entry.Status,
			Availability:   "metadata_only",
			Classification: classification,
			IsTest:         isTest,
		})
	}
	return err
}

func (a *App) sendLogHTTP(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	rows := a.loadSendLog()
	reversed := make([]SendLogEntry, len(rows))
	for i := range rows {
		reversed[len(rows)-1-i] = rows[i]
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "log": reversed, "count": len(reversed)})
}

type sendRequest struct {
	To          string           `json:"to"`
	Subject     string           `json:"subject"`
	Text        string           `json:"text"`
	HTML        string           `json:"html"`
	FromDomain  string           `json:"from_domain"`
	FromPrefix  string           `json:"from_prefix"`
	Attachments []sendAttachment `json:"attachments"`
}

type sendAttachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	DataBase64  string `json:"data_base64"`
}

const (
	maxSendHTMLBytes       = 300_000
	maxSendAttachmentCount = 10
	maxSendAttachmentBytes = 5 << 20
	maxSendTotalBytes      = 8 << 20
)

func (a *App) sendMailHTTP(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	var req sendRequest
	if err := decodeJSONBody(r.Body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	to := strings.TrimSpace(req.To)
	subject := req.Subject
	if subject == "" {
		subject = "(无主题)"
	}
	plain := req.Text
	fromDomain := strings.TrimSpace(req.FromDomain)
	if fromDomain == "" {
		fromDomain = "example.com"
	}
	fromPrefix := strings.TrimSpace(req.FromPrefix)
	if fromPrefix == "" {
		fromPrefix = "noreply"
	}
	if !validSingleAddress(to) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "收件人地址无效"})
		return
	}
	if !localPartRE.MatchString(fromPrefix) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "发件前缀格式无效（1-32 位字母数字 . _ -）"})
		return
	}
	if len([]rune(subject)) > 200 || hasHeaderBreak(subject) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "主题不能超过 200 字符或包含换行"})
		return
	}
	if len([]byte(plain)) > 100000 || len([]byte(req.HTML)) > maxSendHTMLBytes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "正文或 HTML 超出大小限制"})
		return
	}
	if len(req.Attachments) > maxSendAttachmentCount {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "附件数量不能超过 10 个"})
		return
	}
	for _, attachment := range req.Attachments {
		if !validAttachmentName(attachment.Filename) || !validContentType(attachment.ContentType) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "附件名称或类型无效"})
			return
		}
		decoded, err := base64.StdEncoding.DecodeString(attachment.DataBase64)
		if err != nil || len(decoded) > maxSendAttachmentBytes {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "附件编码无效或单个附件超过 5MB"})
			return
		}
	}
	active, _, _ := a.activeDomains()
	if !containsString(active, fromDomain) {
		meta, _ := a.loadDomainMeta()
		if containsString(stringSlice(meta["domains"]), fromDomain) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "该域名已停用或 MX 无效: " + fromDomain})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "发件域名必须是已接入的有效域名: " + strings.Join(active, ",")})
		return
	}
	meta, _ := a.loadDomainMeta()
	if !containsString(stringSlice(meta["sending"]), fromDomain) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "该域名未配置发件权限: " + fromDomain})
		return
	}
	from := fromPrefix + "@" + fromDomain
	_, targetDomain, _ := strings.Cut(to, "@")
	mx, err := a.firstMX(targetDomain)
	if err != nil {
		_ = a.appendSendLog(newSendLog(from, to, subject, "fail: 无 MX"))
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无法解析收件方 MX（" + targetDomain + "）"})
		return
	}
	raw, err := buildMultipartMessage(from, to, subject, plain, req.HTML, req.Attachments, fromDomain)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "邮件格式无效: " + err.Error()})
		return
	}
	a.sendMu.RLock()
	signer := a.dkimSigner
	sender := a.rawSender
	a.sendMu.RUnlock()
	if signer != nil {
		if signed, signErr := signer(raw, fromDomain); signErr == nil && len(signed) > 0 {
			raw = signed
		}
	}
	if err := sender(mx, from, []string{to}, raw); err != nil {
		status := "fail: " + truncateRunes(err.Error(), 80)
		_ = a.appendSendLog(newSendLog(from, to, subject, status))
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "发送失败: " + truncateRunes(err.Error(), 200)})
		return
	}
	a.bumpStat("mails_sent", 1)
	_ = a.appendSendLog(newSendLog(from, to, subject, "ok"))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "msg": fmt.Sprintf("已发送 %s → %s（经 %s）", from, to, mx)})
}

func newSendLog(from, to, subject, status string) SendLogEntry {
	return SendLogEntry{Time: time.Now().Format("01-02 15:04:05"), From: from, To: to, Subject: truncateRunes(subject, 60), Status: status}
}

func validSingleAddress(value string) bool {
	if value == "" || hasHeaderBreak(value) {
		return false
	}
	parsed, err := mail.ParseAddress(value)
	if err != nil || parsed.Address != value || strings.Count(value, "@") != 1 {
		return false
	}
	local, domain, ok := strings.Cut(value, "@")
	return ok && local != "" && domain != "" && !strings.ContainsAny(domain, " \t")
}

func hasHeaderBreak(value string) bool { return strings.ContainsAny(value, "\r\n") }

func buildMessage(from, to, subject, body, fromDomain string) ([]byte, error) {
	return buildMultipartMessage(from, to, subject, body, "", nil, fromDomain)
}

func buildMultipartMessage(from, to, subject, plain, htmlBody string, attachments []sendAttachment, fromDomain string) ([]byte, error) {
	if !validSingleAddress(from) || !validSingleAddress(to) || hasHeaderBreak(subject) {
		return nil, errors.New("header injection")
	}
	decodedAttachments := make([]struct {
		meta sendAttachment
		data []byte
	}, 0, len(attachments))
	total := len([]byte(plain)) + len([]byte(htmlBody))
	for _, attachment := range attachments {
		if !validAttachmentName(attachment.Filename) || !validContentType(attachment.ContentType) {
			return nil, errors.New("invalid attachment")
		}
		data, err := base64.StdEncoding.DecodeString(attachment.DataBase64)
		if err != nil || len(data) > maxSendAttachmentBytes {
			return nil, errors.New("invalid attachment data")
		}
		total += len(data)
		if total > maxSendTotalBytes {
			return nil, errors.New("total message too large")
		}
		decodedAttachments = append(decodedAttachments, struct {
			meta sendAttachment
			data []byte
		}{attachment, data})
	}
	encodedSubject := mime.QEncoding.Encode("UTF-8", subject)
	messageID := "<" + randomHex(12) + "@" + fromDomain + ">"
	var b strings.Builder
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + to + "\r\n")
	b.WriteString("Subject: " + encodedSubject + "\r\n")
	b.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("Message-ID: " + messageID + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	if htmlBody == "" && len(decodedAttachments) == 0 {
		b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
		b.WriteString("Content-Transfer-Encoding: 8bit\r\n\r\n")
		b.WriteString(normalizeCRLF(plain))
		b.WriteString("\r\n")
		return []byte(b.String()), nil
	}
	mixedBoundary := "=_mailgo_mixed_" + randomHex(12)
	b.WriteString("Content-Type: multipart/mixed; boundary=\"" + mixedBoundary + "\"\r\n\r\n")
	b.WriteString("--" + mixedBoundary + "\r\n")
	if htmlBody != "" {
		altBoundary := "=_mailgo_alt_" + randomHex(12)
		b.WriteString("Content-Type: multipart/alternative; boundary=\"" + altBoundary + "\"\r\n\r\n")
		b.WriteString("--" + altBoundary + "\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n")
		b.WriteString(normalizeCRLF(plain) + "\r\n")
		b.WriteString("--" + altBoundary + "\r\nContent-Type: text/html; charset=UTF-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n")
		b.WriteString(normalizeCRLF(htmlBody) + "\r\n")
		b.WriteString("--" + altBoundary + "--\r\n")
	} else {
		b.WriteString("Content-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n")
		b.WriteString(normalizeCRLF(plain) + "\r\n")
	}
	for _, item := range decodedAttachments {
		b.WriteString("--" + mixedBoundary + "\r\n")
		b.WriteString("Content-Type: " + item.meta.ContentType + "; name*=UTF-8''" + url.PathEscape(item.meta.Filename) + "\r\n")
		b.WriteString("Content-Disposition: attachment; filename*=UTF-8''" + url.PathEscape(item.meta.Filename) + "\r\n")
		b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
		b.WriteString(wrapBase64(item.data))
		b.WriteString("\r\n")
	}
	b.WriteString("--" + mixedBoundary + "--\r\n")
	return []byte(b.String()), nil
}

func normalizeCRLF(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, "\r\n", "\n"), "\n", "\r\n")
}

func wrapBase64(data []byte) string {
	encoded := base64.StdEncoding.EncodeToString(data)
	var b strings.Builder
	for len(encoded) > 76 {
		b.WriteString(encoded[:76])
		b.WriteString("\r\n")
		encoded = encoded[76:]
	}
	b.WriteString(encoded)
	return b.String()
}

func validAttachmentName(name string) bool {
	name = strings.TrimSpace(name)
	return name != "" && len([]byte(name)) <= 180 && name != "." && name != ".." && filepath.Base(name) == name && !hasHeaderBreak(name)
}

func validContentType(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && len(value) <= 120 && !hasHeaderBreak(value) && !strings.ContainsAny(value, "\\\"'")
}

func (a *App) firstMX(domain string) (string, error) {
	rows, err := a.lookupMX(domain)
	if err != nil || len(rows) == 0 {
		return "", errors.New("no MX")
	}
	type pair struct {
		priority int
		host     string
	}
	parsed := make([]pair, 0, len(rows))
	for _, row := range rows {
		fields := strings.Fields(row)
		if len(fields) < 2 {
			continue
		}
		priority, parseErr := strconv.Atoi(fields[0])
		if parseErr != nil {
			continue
		}
		parsed = append(parsed, pair{priority: priority, host: strings.TrimSuffix(fields[1], ".")})
	}
	if len(parsed) == 0 {
		return "", errors.New("no MX")
	}
	sort.Slice(parsed, func(i, j int) bool { return parsed[i].priority < parsed[j].priority })
	return parsed[0].host, nil
}

func smtpRawSender(mx, from string, to []string, raw []byte) error {
	address := net.JoinHostPort(mx, "25")
	conn, err := net.DialTimeout("tcp", address, 20*time.Second)
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(25 * time.Second))
	client, err := smtp.NewClient(conn, mx)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer client.Close()
	if err := client.Hello("mail.example.com"); err != nil {
		return err
	}
	if err := client.Mail(from); err != nil {
		return err
	}
	for _, recipient := range to {
		if err := client.Rcpt(recipient); err != nil {
			return err
		}
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := writer.Write(raw); err != nil {
		_ = writer.Close()
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	return client.Quit()
}

func (a *App) signDKIM(raw []byte, domain string) ([]byte, error) {
	keyBytes, err := os.ReadFile(a.cfg.DKIMKeyFile)
	if err != nil {
		return nil, err
	}
	privateKey, err := parseRSAPrivateKey(keyBytes)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	options := &dkim.SignOptions{
		Domain: domain, Selector: a.cfg.DKIMSelector, Signer: privateKey,
		HeaderKeys: []string{"From", "To", "Subject", "Date", "Message-ID", "MIME-Version", "Content-Type"},
	}
	if err := dkim.Sign(&out, bytes.NewReader(raw), options); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func parseRSAPrivateKey(data []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("invalid private key PEM")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	rsaKey, ok := key.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("DKIM key is not RSA")
	}
	return rsaKey, nil
}

func (a *App) SetRawSenderForTest(fn func(mx, from string, to []string, raw []byte) error) {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	a.rawSender = fn
}

func (a *App) SetDKIMSignerForTest(fn func(raw []byte, domain string) ([]byte, error)) {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	a.dkimSigner = fn
}

// SMTP protocol helpers use these small line readers in the next slice.
func readSMTPLine(reader *bufio.Reader) (string, error) {
	line, err := reader.ReadString('\n')
	return strings.TrimRight(line, "\r\n"), err
}

var _ io.Reader
