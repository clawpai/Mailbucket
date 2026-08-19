package app

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const historySchemaVersion = 1

type HistorySavedView struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Tab       string            `json:"tab"`
	Query     map[string]string `json:"query,omitempty"`
	CreatedAt string            `json:"created_at"`
}

type HistorySettings struct {
	SchemaVersion          int                `json:"schema_version"`
	Enabled                bool               `json:"enabled"`
	HideTest               bool               `json:"hide_test"`
	HideBounce             bool               `json:"hide_bounce"`
	MetadataDays           int                `json:"metadata_days"`
	SendDays               int                `json:"send_days"`
	ArchiveDays            int                `json:"archive_days"`
	MaxEvents              int                `json:"max_events"`
	MaxMailboxes           int                `json:"max_mailboxes"`
	MaxArchiveBytes        int64              `json:"max_archive_bytes"`
	ArchiveMaxMessageBytes int64              `json:"archive_max_message_bytes"`
	SavedViews             []HistorySavedView `json:"saved_views,omitempty"`
}

type historyState struct {
	SchemaVersion      int    `json:"schema_version"`
	LastScanAt         string `json:"last_scan_at"`
	LastScanFiles      int    `json:"last_scan_files"`
	LastEventsAdded    int    `json:"last_events_added"`
	LastError          string `json:"last_error,omitempty"`
	ArchiveBytes       int64  `json:"archive_bytes"`
	ScanCursor         string `json:"scan_cursor,omitempty"`
	LegacySendMigrated bool   `json:"legacy_send_migrated"`
}

type MailboxHistoryEntry struct {
	ID             string `json:"id"`
	Address        string `json:"address"`
	LocalPart      string `json:"local_part"`
	Domain         string `json:"domain"`
	Subdomain      string `json:"subdomain,omitempty"`
	Mode           string `json:"mode,omitempty"`
	CreatedAt      string `json:"created_at"`
	RecordedAt     string `json:"recorded_at"`
	LastUsedAt     string `json:"last_used_at"`
	Source         string `json:"source"`
	Status         string `json:"status"`
	IsTest         bool   `json:"is_test"`
	Classification string `json:"classification"`
	Favorite       bool   `json:"favorite,omitempty"`
	Archived       bool   `json:"archived,omitempty"`
	Notes          string `json:"notes,omitempty"`
	ReceivedCount  int    `json:"received_count"`
	UnreadCount    int    `json:"unread_count"`
	LastSubject    string `json:"last_subject,omitempty"`
	UpdatedAt      string `json:"updated_at"`
}

type HistoryEvent struct {
	ID               string   `json:"id"`
	Direction        string   `json:"direction"`
	Source           string   `json:"source"`
	EventAt          string   `json:"event_at,omitempty"`
	ObservedAt       string   `json:"observed_at,omitempty"`
	Address          string   `json:"address,omitempty"`
	From             string   `json:"from,omitempty"`
	To               string   `json:"to,omitempty"`
	Subject          string   `json:"subject,omitempty"`
	Size             int64    `json:"size,omitempty"`
	RawRef           string   `json:"raw_ref,omitempty"`
	ArchiveRef       string   `json:"archive_ref,omitempty"`
	ArchivedAt       string   `json:"archived_at,omitempty"`
	AvailableUntil   string   `json:"available_until,omitempty"`
	Availability     string   `json:"availability"`
	Status           string   `json:"status"`
	IsTest           bool     `json:"is_test"`
	Classification   string   `json:"classification"`
	TestRunID        string   `json:"test_run_id,omitempty"`
	VerificationCode string   `json:"verification_code,omitempty"`
	HasAttachments   bool     `json:"has_attachments,omitempty"`
	Favorite         bool     `json:"favorite,omitempty"`
	Archived         bool     `json:"archived,omitempty"`
	Notes            string   `json:"notes,omitempty"`
	Tags             []string `json:"tags,omitempty"`
	LegacyTime       string   `json:"legacy_time,omitempty"`
}

type mailboxHistoryDocument struct {
	SchemaVersion int                   `json:"schema_version"`
	Entries       []MailboxHistoryEntry `json:"entries"`
}

type historyEventsDocument struct {
	SchemaVersion int            `json:"schema_version"`
	Events        []HistoryEvent `json:"events"`
}

func defaultHistorySettings() HistorySettings {
	return HistorySettings{
		SchemaVersion: historySchemaVersion,
		Enabled:       true, HideTest: true, HideBounce: true,
		MetadataDays: 90, SendDays: 180, ArchiveDays: 30,
		MaxEvents: 20000, MaxMailboxes: 20000,
		MaxArchiveBytes: 256 << 20, ArchiveMaxMessageBytes: 2 << 20,
	}
}

func (a *App) loadHistorySettings() HistorySettings {
	settings := defaultHistorySettings()
	var saved HistorySettings
	if err := readJSON(a.cfg.HistorySettingsFile, &saved); err != nil || saved.SchemaVersion == 0 {
		return settings
	}
	settings.SchemaVersion = historySchemaVersion
	settings.Enabled, settings.HideTest, settings.HideBounce = saved.Enabled, saved.HideTest, saved.HideBounce
	settings.SavedViews = append([]HistorySavedView(nil), saved.SavedViews...)
	if saved.MetadataDays > 0 {
		settings.MetadataDays = saved.MetadataDays
	}
	if saved.SendDays > 0 {
		settings.SendDays = saved.SendDays
	}
	if saved.ArchiveDays > 0 {
		settings.ArchiveDays = saved.ArchiveDays
	}
	if saved.MaxEvents > 0 {
		settings.MaxEvents = saved.MaxEvents
	}
	if saved.MaxMailboxes > 0 {
		settings.MaxMailboxes = saved.MaxMailboxes
	}
	if saved.MaxArchiveBytes > 0 {
		settings.MaxArchiveBytes = saved.MaxArchiveBytes
	}
	if saved.ArchiveMaxMessageBytes > 0 {
		settings.ArchiveMaxMessageBytes = saved.ArchiveMaxMessageBytes
	}
	return settings
}

func (a *App) saveHistorySettings(settings HistorySettings) error {
	settings.SchemaVersion = historySchemaVersion
	return atomicWriteJSON(a.cfg.HistorySettingsFile, settings, 0o600)
}

func (a *App) loadHistoryState() historyState {
	state := historyState{SchemaVersion: historySchemaVersion}
	var saved historyState
	if readJSON(a.cfg.HistoryStateFile, &saved) == nil {
		state = saved
		if state.SchemaVersion == 0 {
			state.SchemaVersion = historySchemaVersion
		}
	}
	return state
}

func (a *App) saveHistoryState(state historyState) error {
	state.SchemaVersion = historySchemaVersion
	return atomicWriteJSON(a.cfg.HistoryStateFile, state, 0o600)
}

func (a *App) loadMailboxHistoryLocked() (mailboxHistoryDocument, error) {
	doc := mailboxHistoryDocument{SchemaVersion: historySchemaVersion, Entries: []MailboxHistoryEntry{}}
	if err := readJSON(a.cfg.MailboxHistoryFile, &doc); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return doc, nil
		}
		return doc, err
	}
	if doc.SchemaVersion == 0 {
		doc.SchemaVersion = historySchemaVersion
	}
	if doc.Entries == nil {
		doc.Entries = []MailboxHistoryEntry{}
	}
	return doc, nil
}

func (a *App) loadHistoryEventsLocked() (historyEventsDocument, error) {
	doc := historyEventsDocument{SchemaVersion: historySchemaVersion, Events: []HistoryEvent{}}
	if err := readJSON(a.cfg.HistoryEventsFile, &doc); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return doc, nil
		}
		return doc, err
	}
	if doc.SchemaVersion == 0 {
		doc.SchemaVersion = historySchemaVersion
	}
	if doc.Events == nil {
		doc.Events = []HistoryEvent{}
	}
	return doc, nil
}

func historyTimestamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func historyID(prefix, seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return prefix + hex.EncodeToString(sum[:])[:24]
}

func (a *App) splitConfiguredAddress(address string) (local, domain, subdomain, mode string) {
	local, full, ok := strings.Cut(strings.TrimSpace(address), "@")
	if !ok {
		return strings.TrimSpace(address), "", "", ""
	}
	full = strings.ToLower(strings.TrimSpace(full))
	meta, _ := a.loadDomainMeta()
	domains := stringSlice(meta["domains"])
	sort.Slice(domains, func(i, j int) bool { return len(domains[i]) > len(domains[j]) })
	for _, base := range domains {
		base = strings.ToLower(base)
		if full == base {
			return strings.TrimSpace(local), base, "", "fixed"
		}
		if strings.HasSuffix(full, "."+base) {
			return strings.TrimSpace(local), base, strings.TrimSuffix(full, "."+base), "wildcard"
		}
	}
	return strings.TrimSpace(local), full, "", "fixed"
}

func classifyHistory(from, to, subject string) (classification string, isTest bool) {
	value := strings.ToLower(strings.Join([]string{from, to, subject}, " "))
	for _, marker := range []string{"delivery report", "delivery status", "mailer-daemon", "mail delivery system", "undelivered", "returned mail", "postmaster@", "bounce@", "mail delivery subsystem"} {
		if strings.Contains(value, marker) {
			return "bounce", false
		}
	}
	for _, marker := range []string{"audit send test", "smtps 465 test", "audit_flow1", "audit-sender@", "audit-smtp@", "mailbox-check", "doccheck"} {
		if strings.Contains(value, marker) {
			return "test", true
		}
	}
	return "production", false
}

func (a *App) recordMailboxHistory(address, source string) error {
	address = strings.TrimSpace(address)
	if address == "" || !strings.Contains(address, "@") {
		return nil
	}
	local, domain, subdomain, mode := a.splitConfiguredAddress(address)
	classification, isTest := classifyHistory("", address, "")
	now := historyTimestamp()
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	doc, err := a.loadMailboxHistoryLocked()
	if err != nil {
		return err
	}
	found := -1
	for i := range doc.Entries {
		if strings.EqualFold(doc.Entries[i].Address, address) {
			found = i
			break
		}
	}
	if found < 0 {
		doc.Entries = append(doc.Entries, MailboxHistoryEntry{
			ID: historyID("mb_", strings.ToLower(address)), Address: address, LocalPart: local,
			Domain: domain, Subdomain: subdomain, Mode: mode, CreatedAt: now, RecordedAt: now,
			LastUsedAt: now, Source: source, Status: "active", IsTest: isTest,
			Classification: classification, UpdatedAt: now,
		})
	} else {
		entry := &doc.Entries[found]
		entry.LastUsedAt, entry.UpdatedAt = now, now
		if entry.Status == "deleted" || entry.Status == "unknown" {
			entry.Status = "active"
		}
		if entry.Source == "" || entry.Source == "browser_legacy" {
			entry.Source = source
		}
		if isTest {
			entry.IsTest, entry.Classification = true, "test"
		}
	}
	return atomicWriteJSON(a.cfg.MailboxHistoryFile, doc, 0o600)
}

func (a *App) markMailboxDeleted(address string) error {
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	doc, err := a.loadMailboxHistoryLocked()
	if err != nil {
		return err
	}
	now := historyTimestamp()
	for i := range doc.Entries {
		if strings.EqualFold(doc.Entries[i].Address, address) {
			doc.Entries[i].Status, doc.Entries[i].UpdatedAt = "deleted", now
		}
	}
	return atomicWriteJSON(a.cfg.MailboxHistoryFile, doc, 0o600)
}

func (a *App) updateMailboxFromEventLocked(doc *mailboxHistoryDocument, event HistoryEvent) {
	if event.Address == "" {
		return
	}
	idx := -1
	for i := range doc.Entries {
		if strings.EqualFold(doc.Entries[i].Address, event.Address) {
			idx = i
			break
		}
	}
	if idx < 0 {
		local, domain, sub, mode := a.splitConfiguredAddress(event.Address)
		doc.Entries = append(doc.Entries, MailboxHistoryEntry{
			ID: historyID("mb_", strings.ToLower(event.Address)), Address: event.Address,
			LocalPart: local, Domain: domain, Subdomain: sub, Mode: mode,
			CreatedAt: event.EventAt, RecordedAt: event.ObservedAt, LastUsedAt: event.ObservedAt,
			Source: "inbucket", Status: "active", IsTest: event.IsTest, Classification: event.Classification,
			UpdatedAt: event.ObservedAt,
		})
		idx = len(doc.Entries) - 1
	}
	entry := &doc.Entries[idx]
	entry.LastUsedAt, entry.UpdatedAt = event.ObservedAt, event.ObservedAt
	entry.ReceivedCount++
	if event.Subject != "" {
		entry.LastSubject = event.Subject
	}
	if event.IsTest {
		entry.IsTest, entry.Classification = true, "test"
	}
}

func (a *App) recordHistoryEvent(event HistoryEvent) error {
	if event.ID == "" {
		event.ID = historyID("ev_", event.Direction+event.Source+event.Address+event.Subject+historyTimestamp())
	}
	if event.ObservedAt == "" {
		event.ObservedAt = historyTimestamp()
	}
	if event.Classification == "" {
		event.Classification, event.IsTest = classifyHistory(event.From, event.To, event.Subject)
	}
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	doc, err := a.loadHistoryEventsLocked()
	if err != nil {
		return err
	}
	for _, existing := range doc.Events {
		if existing.ID == event.ID {
			return nil
		}
	}
	doc.Events = append(doc.Events, event)
	settings := a.loadHistorySettings()
	if len(doc.Events) > settings.MaxEvents {
		doc.Events = doc.Events[len(doc.Events)-settings.MaxEvents:]
	}
	if err := atomicWriteJSON(a.cfg.HistoryEventsFile, doc, 0o600); err != nil {
		return err
	}
	if event.Direction == "in" {
		mailboxes, loadErr := a.loadMailboxHistoryLocked()
		if loadErr == nil {
			a.updateMailboxFromEventLocked(&mailboxes, event)
			_ = atomicWriteJSON(a.cfg.MailboxHistoryFile, mailboxes, 0o600)
		}
	}
	return nil
}

func isLegacyTestSend(entry SendLogEntry) bool {
	classification, test := classifyHistory(entry.From, entry.To, entry.Subject)
	return test || classification == "test"
}

func (a *App) migrateLegacyHistory() error {
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	state := a.loadHistoryState()
	if state.LegacySendMigrated {
		return nil
	}
	events, err := a.loadHistoryEventsLocked()
	if err != nil {
		return err
	}
	var legacy sendLogDocument
	_ = readJSON(a.cfg.SendLogFile, &legacy)
	existing := make(map[string]struct{}, len(events.Events))
	for _, event := range events.Events {
		existing[event.ID] = struct{}{}
	}
	for _, entry := range legacy.Log {
		seed := strings.Join([]string{entry.Time, entry.From, entry.To, entry.Subject, entry.Status}, "\x00")
		id := historyID("legacy_", seed)
		if _, ok := existing[id]; ok {
			continue
		}
		classification, isTest := classifyHistory(entry.From, entry.To, entry.Subject)
		legacyAt := parseLegacyHistoryTime(entry.Time, time.Now())
		eventAt := ""
		observedAt := ""
		if !legacyAt.IsZero() {
			eventAt = legacyAt.Format(time.RFC3339Nano)
			observedAt = eventAt
		} else {
			classification = "legacy_unknown"
		}
		events.Events = append(events.Events, HistoryEvent{
			ID: id, Direction: "out", Source: "legacy_send_log", LegacyTime: entry.Time,
			EventAt: eventAt, ObservedAt: observedAt,
			From: entry.From, To: entry.To, Subject: entry.Subject, Status: entry.Status,
			Availability: "metadata_only", IsTest: isTest, Classification: classification,
		})
	}
	settings := a.loadHistorySettings()
	if len(events.Events) > settings.MaxEvents {
		events.Events = events.Events[len(events.Events)-settings.MaxEvents:]
	}
	if err := atomicWriteJSON(a.cfg.HistoryEventsFile, events, 0o600); err != nil {
		return err
	}
	state.LegacySendMigrated = true
	state.LastError = ""
	return a.saveHistoryState(state)
}

func (a *App) archiveRawMail(path, eventID string, maxBytes int64) (string, int64, error) {
	if maxBytes <= 0 {
		return "", 0, nil
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() > maxBytes {
		return "", 0, nil
	}
	if err := os.MkdirAll(a.cfg.HistoryArchiveDir, 0o700); err != nil {
		return "", 0, err
	}
	ref := filepath.Join(a.cfg.HistoryArchiveDir, eventID+".eml.gz")
	if existing, err := os.Stat(ref); err == nil {
		return ref, existing.Size(), nil
	}
	in, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(ref, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return ref, 0, nil
		}
		return "", 0, err
	}
	gz := gzip.NewWriter(out)
	_, copyErr := io.Copy(gz, io.LimitReader(in, maxBytes))
	if closeErr := gz.Close(); copyErr == nil {
		copyErr = closeErr
	}
	if closeErr := out.Close(); copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		_ = os.Remove(ref)
		return "", 0, copyErr
	}
	stat, err := os.Stat(ref)
	if err != nil {
		return ref, 0, err
	}
	return ref, stat.Size(), nil
}

func pruneHistoryByTTL(events *historyEventsDocument, mailboxes *mailboxHistoryDocument, settings HistorySettings, now time.Time) []string {
	var archives []string
	metadataCutoff := now.Add(-time.Duration(settings.MetadataDays) * 24 * time.Hour)
	sendCutoff := now.Add(-time.Duration(settings.SendDays) * 24 * time.Hour)
	archiveCutoff := now.Add(-time.Duration(settings.ArchiveDays) * 24 * time.Hour)
	kept := events.Events[:0]
	for _, event := range events.Events {
		if event.ArchiveRef != "" {
			archivedAt := parseHistoryTime(event.ArchivedAt)
			if archivedAt.IsZero() {
				if info, err := os.Stat(event.ArchiveRef); err == nil {
					archivedAt = info.ModTime()
				}
			}
			if !archivedAt.IsZero() && archivedAt.Before(archiveCutoff) {
				archives = append(archives, event.ArchiveRef)
				event.ArchiveRef = ""
				event.ArchivedAt = ""
				event.Availability = "metadata_only"
			}
		}
		when := historyEventTime(event)
		cutoff := metadataCutoff
		if event.Direction == "out" {
			cutoff = sendCutoff
		}
		if !when.IsZero() && when.Before(cutoff) {
			if event.ArchiveRef != "" {
				archives = append(archives, event.ArchiveRef)
			}
			continue
		}
		kept = append(kept, event)
	}
	events.Events = kept
	mailboxCutoff := metadataCutoff
	mbKept := mailboxes.Entries[:0]
	for _, entry := range mailboxes.Entries {
		when, _ := time.Parse(time.RFC3339Nano, entry.UpdatedAt)
		if entry.Status == "deleted" && !when.IsZero() && when.Before(mailboxCutoff) {
			continue
		}
		mbKept = append(mbKept, entry)
	}
	mailboxes.Entries = mbKept
	return archives
}

func (a *App) scanHistory() (historyState, error) {
	settings := a.loadHistorySettings()
	state := a.loadHistoryState()
	if !settings.Enabled {
		state.LastScanAt = historyTimestamp()
		_ = a.saveHistoryState(state)
		return state, nil
	}
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	events, err := a.loadHistoryEventsLocked()
	if err != nil {
		state.LastError = err.Error()
		_ = a.saveHistoryState(state)
		return state, err
	}
	mailboxes, err := a.loadMailboxHistoryLocked()
	if err != nil {
		state.LastError = err.Error()
		_ = a.saveHistoryState(state)
		return state, err
	}
	existing := make(map[string]struct{}, len(events.Events))
	for _, event := range events.Events {
		existing[event.ID] = struct{}{}
	}
	for _, archive := range pruneHistoryByTTL(&events, &mailboxes, settings, time.Now()) {
		_ = os.Remove(archive)
	}
	archiveBytes := archiveDirBytes(a.cfg.HistoryArchiveDir)
	files, added := 0, 0
	var walkErr error
	started := time.Now()
	const maxFilesPerScan = 1000
	const maxScanDuration = 2 * time.Second
	// WalkDir is deterministic (lexical order), so persist the last candidate
	// path.  Skipping already-indexed files must not consume the scan budget;
	// otherwise the first 1000 old messages can starve the tail forever.
	oldCursor := state.ScanCursor
	nextCursor := oldCursor
	if oldCursor != "" {
		if info, err := os.Stat(oldCursor); err != nil || info.IsDir() {
			// The cursor points at the last scanned path. If that path was
			// deleted, restart from the beginning rather than skipping the
			// entire lexical prefix and losing newly-created files there.
			oldCursor = ""
			nextCursor = ""
		}
	}
	stopped := false
	_ = filepath.WalkDir(a.cfg.MailDataBase, func(path string, entry os.DirEntry, walk error) error {
		if files >= maxFilesPerScan || time.Since(started) >= maxScanDuration {
			stopped = true
			return filepath.SkipAll
		}
		if walk != nil {
			walkErr = walk
			return nil
		}
		if entry == nil || entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(strings.ToLower(entry.Name()), ".raw") {
			return nil
		}
		if oldCursor != "" && path <= oldCursor {
			return nil
		}
		nextCursor = path
		files++
		info, statErr := entry.Info()
		if statErr != nil {
			return nil
		}
		eventID := historyID("in_", fmt.Sprintf("%s:%d:%d", path, info.ModTime().UnixNano(), info.Size()))
		if _, ok := existing[eventID]; ok {
			return nil
		}
		parsed, parseErr := parseRawMail(path, true)
		if parseErr != nil {
			return nil
		}
		classification, isTest := classifyHistory(parsed.From, parsed.To, parsed.Subject)
		observed := historyTimestamp()
		eventAt := info.ModTime().UTC().Format(time.RFC3339Nano)
		event := HistoryEvent{
			ID: eventID, Direction: "in", Source: "inbucket", EventAt: eventAt, ObservedAt: observed,
			Address: parsed.To, From: parsed.From, To: parsed.To, Subject: parsed.Subject, Size: info.Size(),
			RawRef: path, AvailableUntil: info.ModTime().Add(5 * time.Minute).UTC().Format(time.RFC3339Nano),
			Availability: "live", Status: "received", IsTest: isTest, Classification: classification,
			VerificationCode: text(extractCode(parsed.Subject, parsed.Text)),
			HasAttachments:   strings.Contains(strings.ToLower(parsed.Subject), "attachment") || strings.Contains(strings.ToLower(parsed.Subject), "附件"),
		}
		if archiveBytes < settings.MaxArchiveBytes {
			if ref, archiveSize, archiveErr := a.archiveRawMail(path, eventID, settings.ArchiveMaxMessageBytes); archiveErr == nil && ref != "" && archiveBytes+archiveSize <= settings.MaxArchiveBytes {
				event.ArchiveRef = ref
				event.ArchivedAt = historyTimestamp()
				archiveBytes += archiveSize
			} else if ref != "" && archiveBytes+archiveSize > settings.MaxArchiveBytes {
				_ = os.Remove(ref)
			}
		}
		events.Events = append(events.Events, event)
		existing[eventID] = struct{}{}
		a.updateMailboxFromEventLocked(&mailboxes, event)
		added++
		return nil
	})
	if !stopped {
		// The cursor reached the end of a complete pass.  The next scan starts
		// from the beginning, allowing files created before the previous cursor
		// to be discovered without needing a full directory sort in memory.
		state.ScanCursor = ""
	} else {
		state.ScanCursor = nextCursor
	}
	if walkErr != nil && !errors.Is(walkErr, filepath.SkipAll) {
		state.LastError = walkErr.Error()
	} else {
		state.LastError = ""
	}
	if len(events.Events) > settings.MaxEvents {
		events.Events = events.Events[len(events.Events)-settings.MaxEvents:]
	}
	if len(mailboxes.Entries) > settings.MaxMailboxes {
		mailboxes.Entries = mailboxes.Entries[len(mailboxes.Entries)-settings.MaxMailboxes:]
	}
	if err := atomicWriteJSON(a.cfg.HistoryEventsFile, events, 0o600); err != nil {
		state.LastError = err.Error()
		_ = a.saveHistoryState(state)
		return state, err
	}
	if err := atomicWriteJSON(a.cfg.MailboxHistoryFile, mailboxes, 0o600); err != nil {
		state.LastError = err.Error()
		_ = a.saveHistoryState(state)
		return state, err
	}
	state.LastScanAt, state.LastScanFiles, state.LastEventsAdded = historyTimestamp(), files, added
	state.ArchiveBytes = archiveDirBytes(a.cfg.HistoryArchiveDir)
	if err := a.saveHistoryState(state); err != nil {
		return state, err
	}
	if walkErr != nil && !errors.Is(walkErr, filepath.SkipAll) {
		return state, walkErr
	}
	return state, nil
}

func archiveDirBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry != nil && !entry.IsDir() {
			if info, statErr := entry.Info(); statErr == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

func historyEventTime(event HistoryEvent) time.Time {
	for _, value := range []string{event.EventAt, event.ObservedAt} {
		if parsed := parseHistoryTime(value); !parsed.IsZero() {
			return parsed
		}
	}
	if parsed := parseLegacyHistoryTime(event.LegacyTime, time.Now()); !parsed.IsZero() {
		return parsed
	}
	return time.Time{}
}

func parseHistoryTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed
		}
	}
	return time.Time{}
}

func parseLegacyHistoryTime(value string, now time.Time) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	if parsed := parseHistoryTime(value); !parsed.IsZero() {
		return parsed
	}
	for _, layout := range []string{"01-02 15:04:05", "1-2 15:04:05"} {
		candidate := fmt.Sprintf("%04d-%s", now.In(time.Local).Year(), value)
		if parsed, err := time.ParseInLocation("2006-"+layout, candidate, time.Local); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}

func historyEventPublic(event HistoryEvent) map[string]any {
	return map[string]any{
		"id": event.ID, "direction": event.Direction, "type": event.Direction, "source": event.Source,
		"eventAt": event.EventAt, "observedAt": event.ObservedAt, "address": event.Address,
		"from": event.From, "to": event.To, "subject": event.Subject, "size": event.Size,
		"rawRef": event.RawRef, "archiveRef": event.ArchiveRef, "availableUntil": event.AvailableUntil,
		"availability": event.Availability, "status": event.Status, "isTest": event.IsTest,
		"classification": event.Classification, "verificationCode": event.VerificationCode,
		"hasAttachments": event.HasAttachments, "favorite": event.Favorite, "archived": event.Archived, "notes": event.Notes, "tags": event.Tags, "legacyTime": event.LegacyTime,
	}
}

func parseHistorySince(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

func (a *App) historyEventsFiltered(r *http.Request, direction string) ([]HistoryEvent, HistorySettings, error) {
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	doc, err := a.loadHistoryEventsLocked()
	if err != nil {
		return nil, HistorySettings{}, err
	}
	settings := a.loadHistorySettings()
	includeTest := r.URL.Query().Get("include_test") == "1" || r.URL.Query().Get("show_test") == "1"
	includeBounce := r.URL.Query().Get("include_bounce") == "1" || r.URL.Query().Get("show_system") == "1"
	includeArchived := r.URL.Query().Get("include_archived") == "1"
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	classification := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("classification")))
	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	since := parseHistorySince(r.URL.Query().Get("since"))
	out := make([]HistoryEvent, 0, len(doc.Events))
	for _, event := range doc.Events {
		if direction != "" && event.Direction != direction {
			continue
		}
		if event.IsTest && settings.HideTest && !includeTest {
			continue
		}
		if event.Classification == "bounce" && settings.HideBounce && !includeBounce {
			continue
		}
		if event.Archived && !includeArchived {
			continue
		}
		if classification != "" && strings.ToLower(event.Classification) != classification {
			continue
		}
		if status != "" && strings.ToLower(event.Status) != status {
			continue
		}
		if !since.IsZero() && historyEventTime(event).Before(since) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(strings.Join([]string{event.Address, event.From, event.To, event.Subject, event.VerificationCode}, " ")), q) {
			continue
		}
		out = append(out, event)
	}
	sort.SliceStable(out, func(i, j int) bool { return historyEventTime(out[i]).After(historyEventTime(out[j])) })
	if after := r.URL.Query().Get("after"); after != "" {
		for i := range out {
			if out[i].ID == after {
				out = out[i+1:]
				break
			}
		}
	}
	return out, settings, nil
}

func historyLimitOffset(r *http.Request) (limit, offset int) {
	limit, offset = 20, 0
	if value, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && value > 0 {
		limit = value
	}
	if value, err := strconv.Atoi(r.URL.Query().Get("offset")); err == nil && value >= 0 {
		offset = value
	}
	if limit > 100 {
		limit = 100
	}
	return
}

func (a *App) historyOverview(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	events, settings, err := a.historyEventsFiltered(r, "")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史数据读取失败"})
		return
	}
	a.historyMu.Lock()
	mailboxes, mbErr := a.loadMailboxHistoryLocked()
	state := a.loadHistoryState()
	a.historyMu.Unlock()
	if mbErr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "邮箱历史读取失败"})
		return
	}
	inCount, outCount, testCount := 0, 0, 0
	for _, event := range events {
		if event.Direction == "in" {
			inCount++
		} else if event.Direction == "out" {
			outCount++
		}
		if event.IsTest {
			testCount++
		}
	}
	latest := make([]map[string]any, 0, 5)
	for i := 0; i < len(events) && i < 5; i++ {
		latest = append(latest, historyEventPublic(events[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
		"mailboxes": len(mailboxes.Entries), "events": len(events), "inbound": inCount, "outbound": outCount,
		"tests": testCount, "archiveBytes": state.ArchiveBytes, "lastScanAt": state.LastScanAt,
		"lastScanFiles": state.LastScanFiles, "lastEventsAdded": state.LastEventsAdded, "lastError": state.LastError,
		"settings": settings, "latest": latest,
	}})
}

func (a *App) historyMessages(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	direction := r.URL.Query().Get("direction")
	if direction == "" {
		direction = "in"
	}
	events, _, err := a.historyEventsFiltered(r, direction)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史邮件读取失败"})
		return
	}
	limit, offset := historyLimitOffset(r)
	total := len(events)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	items := make([]map[string]any, 0, end-offset)
	for _, event := range events[offset:end] {
		items = append(items, historyEventPublic(event))
	}
	next := ""
	if end < total && len(items) > 0 {
		next, _ = items[len(items)-1]["id"].(string)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items, "messages": items, "total": total, "nextCursor": next}})
}

func (a *App) historySends(w http.ResponseWriter, r *http.Request) {
	clone := r.Clone(r.Context())
	query := r.URL.Query()
	query.Set("direction", "out")
	clone.URL.RawQuery = query.Encode()
	a.historyMessages(w, clone)
}

func (a *App) historyMailboxes(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	a.historyMu.Lock()
	doc, err := a.loadMailboxHistoryLocked()
	a.historyMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史邮箱读取失败"})
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	classification := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("classification")))
	includeTest := r.URL.Query().Get("include_test") == "1"
	includeArchived := r.URL.Query().Get("include_archived") == "1"
	since := parseHistorySince(r.URL.Query().Get("since"))
	items := make([]MailboxHistoryEntry, 0, len(doc.Entries))
	for _, entry := range doc.Entries {
		if entry.IsTest && !includeTest {
			continue
		}
		if entry.Archived && !includeArchived {
			continue
		}
		if status != "" && strings.ToLower(entry.Status) != status {
			continue
		}
		if classification != "" && strings.ToLower(entry.Classification) != classification {
			continue
		}
		if !since.IsZero() {
			updated, parseErr := time.Parse(time.RFC3339Nano, entry.UpdatedAt)
			if parseErr != nil || updated.Before(since) {
				continue
			}
		}
		if q != "" && !strings.Contains(strings.ToLower(strings.Join([]string{entry.Address, entry.Domain, entry.Source, entry.LastSubject}, " ")), q) {
			continue
		}
		items = append(items, entry)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].UpdatedAt > items[j].UpdatedAt })
	limit, offset := historyLimitOffset(r)
	total := len(items)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items[offset:end], "total": total, "nextCursor": ""}})
}

func decodeHistoryBody(r *http.Request) (map[string]any, error) {
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		return nil, err
	}
	if body == nil {
		body = map[string]any{}
	}
	return body, nil
}

func (a *App) historyMailboxCreate(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	body, err := decodeHistoryBody(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	address := text(body["address"])
	if address == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "address required"})
		return
	}
	if err := a.recordMailboxHistory(address, text(body["source"])); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史邮箱写入失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"address": address}})
}

func (a *App) historyMailboxUpdate(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	id := r.PathValue("id")
	body, err := decodeHistoryBody(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	doc, err := a.loadMailboxHistoryLocked()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史邮箱读取失败"})
		return
	}
	for i := range doc.Entries {
		if doc.Entries[i].ID != id {
			continue
		}
		if value, ok := body["favorite"]; ok {
			doc.Entries[i].Favorite = boolValue(value)
		}
		if value, ok := body["archived"]; ok {
			doc.Entries[i].Archived = boolValue(value)
		}
		if value, ok := body["notes"]; ok {
			doc.Entries[i].Notes = truncateRunes(text(value), 500)
		}
		doc.Entries[i].UpdatedAt = historyTimestamp()
		if err := atomicWriteJSON(a.cfg.MailboxHistoryFile, doc, 0o600); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史邮箱保存失败"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": doc.Entries[i]})
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "历史邮箱不存在"})
}

func (a *App) historyMailboxDelete(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	id := r.PathValue("id")
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	doc, err := a.loadMailboxHistoryLocked()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史邮箱读取失败"})
		return
	}
	kept := doc.Entries[:0]
	removed := false
	for _, entry := range doc.Entries {
		if entry.ID == id {
			removed = true
			continue
		}
		kept = append(kept, entry)
	}
	if !removed {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "历史邮箱不存在"})
		return
	}
	doc.Entries = kept
	if err := atomicWriteJSON(a.cfg.MailboxHistoryFile, doc, 0o600); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史邮箱删除失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) parseHistoryEventMail(event HistoryEvent) (parsedRawMail, error) {
	var raw []byte
	if event.ArchiveRef != "" {
		file, err := os.Open(event.ArchiveRef)
		if err != nil {
			return parsedRawMail{}, err
		}
		defer file.Close()
		gz, err := gzip.NewReader(file)
		if err != nil {
			return parsedRawMail{}, err
		}
		raw, err = io.ReadAll(io.LimitReader(gz, 32<<20))
		_ = gz.Close()
		if err != nil {
			return parsedRawMail{}, err
		}
	} else if event.RawRef != "" {
		raw, _ = os.ReadFile(event.RawRef)
	} else {
		return parsedRawMail{}, errors.New("no raw reference")
	}
	return parseRawBytes(raw, true)
}

func parseRawBytes(raw []byte, full bool) (parsedRawMail, error) {
	message, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return parsedRawMail{}, err
	}
	fromParsed := parseAddress(message.Header.Get("From"))
	toParsed := parseAddress(message.Header.Get("To"))
	from, _ := fromParsed["address"].(string)
	to, _ := toParsed["address"].(string)
	decoder := new(mime.WordDecoder)
	subject, decodeErr := decoder.DecodeHeader(message.Header.Get("Subject"))
	if decodeErr != nil {
		subject = message.Header.Get("Subject")
	}
	parsed := parsedRawMail{From: from, To: to, Subject: subject, Date: message.Header.Get("Date")}
	if !full {
		return parsed, nil
	}
	mediaType, params, _ := mime.ParseMediaType(message.Header.Get("Content-Type"))
	if strings.HasPrefix(mediaType, "multipart/") && params["boundary"] != "" {
		reader := multipart.NewReader(message.Body, params["boundary"])
		for {
			part, nextErr := reader.NextPart()
			if errors.Is(nextErr, io.EOF) {
				break
			}
			if nextErr != nil {
				break
			}
			body, _ := decodeMailBody(part.Header, io.LimitReader(part, 16<<20))
			partType, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
			if partType == "text/plain" && parsed.Text == "" {
				parsed.Text = body
			}
			if partType == "text/html" && parsed.HTML == "" {
				parsed.HTML = body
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
	parsed.Text, parsed.HTML = truncateRunes(parsed.Text, 8000), truncateRunes(parsed.HTML, 16000)
	return parsed, nil
}

func (a *App) historyMessageDetail(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	id := r.PathValue("id")
	a.historyMu.Lock()
	doc, err := a.loadHistoryEventsLocked()
	a.historyMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史记录读取失败"})
		return
	}
	for _, event := range doc.Events {
		if event.ID != id {
			continue
		}
		data := historyEventPublic(event)
		data["direction"] = event.Direction
		if event.Direction == "in" {
			parsed, parseErr := a.parseHistoryEventMail(event)
			if parseErr == nil {
				data["text"], data["html"] = parsed.Text, parsed.HTML
				data["from"], data["to"], data["subject"], data["date"] = parsed.From, parsed.To, parsed.Subject, parsed.Date
				if code := extractCode(parsed.Subject, parsed.Text); code != nil {
					data["verificationCode"] = code
				}
			} else {
				data["availability"] = "metadata_only"
				data["detailError"] = "邮件正文已清理，当前仅保留元数据"
			}
		}
		if event.Direction == "out" {
			data["detailError"] = "发件记录仅保留元数据"
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "历史记录不存在"})
}

func (a *App) historyMessageDelete(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	id := r.PathValue("id")
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	doc, err := a.loadHistoryEventsLocked()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史记录读取失败"})
		return
	}
	kept := doc.Events[:0]
	removed := false
	archive := ""
	for _, event := range doc.Events {
		if event.ID == id {
			removed = true
			archive = event.ArchiveRef
			continue
		}
		kept = append(kept, event)
	}
	if !removed {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "历史记录不存在"})
		return
	}
	doc.Events = kept
	if err := atomicWriteJSON(a.cfg.HistoryEventsFile, doc, 0o600); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史记录删除失败"})
		return
	}
	if err := a.saveHistoryState(a.loadHistoryState()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史状态保存失败"})
		return
	}
	if archive != "" {
		_ = os.Remove(archive)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) historySendPatch(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	body, err := decodeHistoryBody(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	id := r.PathValue("id")
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	doc, err := a.loadHistoryEventsLocked()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史记录读取失败"})
		return
	}
	for i := range doc.Events {
		if doc.Events[i].ID != id {
			continue
		}
		if value, ok := body["is_test"]; ok {
			doc.Events[i].IsTest = boolValue(value)
			if doc.Events[i].IsTest {
				doc.Events[i].Classification = "test"
			}
		}
		if value, ok := body["classification"]; ok {
			doc.Events[i].Classification = truncateRunes(text(value), 32)
		}
		if value, ok := body["favorite"]; ok {
			doc.Events[i].Favorite = boolValue(value)
		}
		if value, ok := body["archived"]; ok {
			doc.Events[i].Archived = boolValue(value)
		}
		if value, ok := body["notes"]; ok {
			doc.Events[i].Notes = truncateRunes(text(value), 500)
		}
		if value, ok := body["tags"]; ok {
			doc.Events[i].Tags = boundedTags(value, 12, 32)
		}
		if err := atomicWriteJSON(a.cfg.HistoryEventsFile, doc, 0o600); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史记录保存失败"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": historyEventPublic(doc.Events[i])})
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "历史记录不存在"})
}

func (a *App) historyBatchPatch(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	body, err := decodeHistoryBody(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	var ids []string
	switch x := body["ids"].(type) {
	case []any:
		for _, v := range x {
			ids = append(ids, text(v))
		}
	case []string:
		ids = append(ids, x...)
	}
	if len(ids) == 0 || len(ids) > 100 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "ids 数量需为 1-100"})
		return
	}
	patch := map[string]any{}
	for _, key := range []string{"favorite", "archived", "notes", "tags", "classification", "is_test"} {
		if v, ok := body[key]; ok {
			patch[key] = v
		}
	}
	if len(patch) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "没有可更新字段"})
		return
	}
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	doc, err := a.loadHistoryEventsLocked()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史记录读取失败"})
		return
	}
	wanted := map[string]struct{}{}
	for _, id := range ids {
		wanted[id] = struct{}{}
	}
	changed := 0
	for i := range doc.Events {
		if _, ok := wanted[doc.Events[i].ID]; !ok {
			continue
		}
		if v, ok := patch["favorite"]; ok {
			doc.Events[i].Favorite = boolValue(v)
		}
		if v, ok := patch["archived"]; ok {
			doc.Events[i].Archived = boolValue(v)
		}
		if v, ok := patch["notes"]; ok {
			doc.Events[i].Notes = truncateRunes(text(v), 500)
		}
		if v, ok := patch["tags"]; ok {
			doc.Events[i].Tags = boundedTags(v, 12, 32)
		}
		if v, ok := patch["classification"]; ok {
			doc.Events[i].Classification = truncateRunes(text(v), 32)
		}
		if v, ok := patch["is_test"]; ok {
			doc.Events[i].IsTest = boolValue(v)
			if doc.Events[i].IsTest {
				doc.Events[i].Classification = "test"
			}
		}
		changed++
	}
	if changed == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "没有匹配的历史记录"})
		return
	}
	if err := atomicWriteJSON(a.cfg.HistoryEventsFile, doc, 0o600); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史记录保存失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"updated": changed}})
}

func boundedTags(value any, maxTags, maxLen int) []string {
	var raw []string
	switch x := value.(type) {
	case []any:
		for _, item := range x {
			raw = append(raw, text(item))
		}
	case []string:
		raw = append(raw, x...)
	case string:
		raw = strings.Split(x, ",")
	}
	out, seen := make([]string, 0, maxTags), map[string]struct{}{}
	for _, tag := range raw {
		tag = strings.TrimSpace(truncateRunes(tag, maxLen))
		if tag == "" {
			continue
		}
		key := strings.ToLower(tag)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, tag)
		if len(out) >= maxTags {
			break
		}
	}
	return out
}

func (a *App) historyCleanupTargets() (events, mailboxes, legacy int) {
	a.historyMu.Lock()
	doc, _ := a.loadHistoryEventsLocked()
	mb, _ := a.loadMailboxHistoryLocked()
	a.historyMu.Unlock()
	for _, event := range doc.Events {
		if event.IsTest || event.Classification == "test" {
			events++
		}
	}
	for _, entry := range mb.Entries {
		if entry.IsTest || entry.Classification == "test" {
			mailboxes++
		}
	}
	var log sendLogDocument
	_ = readJSON(a.cfg.SendLogFile, &log)
	for _, item := range log.Log {
		if isLegacyTestSend(item) {
			legacy++
		}
	}
	return
}

func (a *App) historyCleanupPreview(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	e, m, l := a.historyCleanupTargets()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"scope": "test", "events": e, "mailboxes": m, "legacySendLog": l}})
}

func (a *App) historyCleanup(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	body, err := decodeHistoryBody(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	if scope := text(body["scope"]); scope != "" && scope != "test" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "当前只允许清理 test 范围"})
		return
	}
	a.historyMu.Lock()
	eventsDoc, eErr := a.loadHistoryEventsLocked()
	mbDoc, mErr := a.loadMailboxHistoryLocked()
	if eErr != nil || mErr != nil {
		a.historyMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史数据读取失败"})
		return
	}
	keptEvents := eventsDoc.Events[:0]
	removedEvents := 0
	for _, event := range eventsDoc.Events {
		if event.IsTest || event.Classification == "test" {
			removedEvents++
			if event.ArchiveRef != "" {
				_ = os.Remove(event.ArchiveRef)
			}
			continue
		}
		keptEvents = append(keptEvents, event)
	}
	eventsDoc.Events = keptEvents
	keptMailboxes := mbDoc.Entries[:0]
	removedMailboxes := 0
	for _, entry := range mbDoc.Entries {
		if entry.IsTest || entry.Classification == "test" {
			removedMailboxes++
			continue
		}
		keptMailboxes = append(keptMailboxes, entry)
	}
	mbDoc.Entries = keptMailboxes
	writeErr := atomicWriteJSON(a.cfg.HistoryEventsFile, eventsDoc, 0o600)
	if writeErr == nil {
		writeErr = atomicWriteJSON(a.cfg.MailboxHistoryFile, mbDoc, 0o600)
	}
	a.historyMu.Unlock()
	legacyRemoved := a.cleanLegacyTestSendLog()
	if writeErr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "清理历史失败"})
		return
	}
	if err := a.saveHistoryState(a.loadHistoryState()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史状态保存失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"events": removedEvents, "mailboxes": removedMailboxes, "legacySendLog": legacyRemoved}})
}

func (a *App) cleanLegacyTestSendLog() int {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	var doc sendLogDocument
	if readJSON(a.cfg.SendLogFile, &doc) != nil {
		return 0
	}
	kept := doc.Log[:0]
	removed := 0
	for _, item := range doc.Log {
		if isLegacyTestSend(item) {
			removed++
			continue
		}
		kept = append(kept, item)
	}
	if removed > 0 {
		doc.Log = kept
		_ = atomicWriteJSON(a.cfg.SendLogFile, doc, 0o600)
	}
	return removed
}

func (a *App) historySavedViewsHTTP(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	settings := a.loadHistorySettings()
	if r.Method == http.MethodGet {
		views := append([]HistorySavedView(nil), settings.SavedViews...)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": views})
		return
	}
	body, err := decodeHistoryBody(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	if r.Method == http.MethodPost {
		name := truncateRunes(text(body["name"]), 64)
		tab := truncateRunes(text(body["tab"]), 32)
		if name == "" || tab == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "name 和 tab 必填"})
			return
		}
		view := HistorySavedView{ID: historyID("view_", name+historyTimestamp()), Name: name, Tab: tab, CreatedAt: historyTimestamp(), Query: map[string]string{}}
		if raw, ok := body["query"].(map[string]any); ok {
			for k, v := range raw {
				if len(view.Query) >= 16 {
					break
				}
				view.Query[truncateRunes(k, 32)] = truncateRunes(text(v), 200)
			}
		}
		settings.SavedViews = append(settings.SavedViews, view)
		if len(settings.SavedViews) > 20 {
			settings.SavedViews = settings.SavedViews[len(settings.SavedViews)-20:]
		}
		if err := a.saveHistorySettings(settings); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存视图失败"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": view})
		return
	}
	if r.Method == http.MethodDelete {
		id := text(body["id"])
		kept := settings.SavedViews[:0]
		removed := false
		for _, view := range settings.SavedViews {
			if view.ID == id {
				removed = true
				continue
			}
			kept = append(kept, view)
		}
		if !removed {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "视图不存在"})
			return
		}
		settings.SavedViews = kept
		if err := a.saveHistorySettings(settings); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "删除视图失败"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	w.WriteHeader(http.StatusMethodNotAllowed)
}

func (a *App) historySettingsHTTP(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	if r.Method == http.MethodGet {
		settings := a.loadHistorySettings()
		if _, err := os.Stat(a.cfg.HistorySettingsFile); errors.Is(err, os.ErrNotExist) {
			if saveErr := a.saveHistorySettings(settings); saveErr != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史设置初始化失败"})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": settings})
		return
	}
	body, err := decodeHistoryBody(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	settings := a.loadHistorySettings()
	if value, ok := body["enabled"]; ok {
		settings.Enabled = boolValue(value)
	}
	if value, ok := body["hide_test"]; ok {
		settings.HideTest = boolValue(value)
	}
	if value, ok := body["hide_bounce"]; ok {
		settings.HideBounce = boolValue(value)
	}
	ranges := map[string]struct {
		target   *int
		min, max int
	}{
		"metadata_days": {&settings.MetadataDays, 1, 3650}, "send_days": {&settings.SendDays, 1, 3650}, "archive_days": {&settings.ArchiveDays, 1, 3650},
		"max_events": {&settings.MaxEvents, 100, 1000000}, "max_mailboxes": {&settings.MaxMailboxes, 100, 1000000},
	}
	for key, spec := range ranges {
		if value, ok := body[key]; ok {
			n := int(number(value))
			if n < spec.min || n > spec.max {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": key + " 超出允许范围"})
				return
			}
			*spec.target = n
		}
	}
	for key, target := range map[string]*int64{"max_archive_bytes": &settings.MaxArchiveBytes, "archive_max_message_bytes": &settings.ArchiveMaxMessageBytes} {
		if value, ok := body[key]; ok {
			n := int64(number(value))
			if n <= 0 || n > 4<<30 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": key + " 超出允许范围"})
				return
			}
			*target = n
		}
	}
	if err := a.saveHistorySettings(settings); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "历史设置保存失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": settings})
}

func (a *App) historyRescan(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	state, err := a.scanHistory()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "重新扫描失败", "data": state})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": state})
}

func (a *App) historyExport(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	kind := r.URL.Query().Get("kind")
	if kind == "" {
		kind = "messages"
	}
	format := strings.ToLower(r.URL.Query().Get("format"))
	if format == "" {
		format = "json"
	}
	if kind == "mailboxes" {
		a.historyMu.Lock()
		doc, err := a.loadMailboxHistoryLocked()
		if err == nil {
			doc.Entries = append([]MailboxHistoryEntry(nil), doc.Entries...)
		}
		a.historyMu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "导出失败"})
			return
		}
		q := r.URL.Query()
		search, classification, status := strings.ToLower(strings.TrimSpace(q.Get("q"))), strings.ToLower(strings.TrimSpace(q.Get("classification"))), strings.ToLower(strings.TrimSpace(q.Get("status")))
		since := parseHistorySince(q.Get("since"))
		includeTest := q.Get("include_test") == "1"
		includeArchived := q.Get("include_archived") == "1"
		filtered := doc.Entries[:0]
		for _, entry := range doc.Entries {
			if entry.IsTest && !includeTest {
				continue
			}
			if entry.Archived && !includeArchived {
				continue
			}
			if classification != "" && strings.ToLower(entry.Classification) != classification {
				continue
			}
			if status != "" && strings.ToLower(entry.Status) != status {
				continue
			}
			if !since.IsZero() {
				updated, parseErr := time.Parse(time.RFC3339Nano, entry.UpdatedAt)
				if parseErr != nil || updated.Before(since) {
					continue
				}
			}
			if search != "" && !strings.Contains(strings.ToLower(strings.Join([]string{entry.Address, entry.Domain, entry.Source, entry.LastSubject}, " ")), search) {
				continue
			}
			filtered = append(filtered, entry)
		}
		doc.Entries = filtered
		if format == "csv" {
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			w.Header().Set("Content-Disposition", "attachment; filename=mailboxes.csv")
			writer := csv.NewWriter(w)
			_ = writer.Write([]string{"id", "address", "domain", "status", "source", "created_at", "last_used_at", "received_count", "is_test"})
			for _, x := range doc.Entries {
				_ = writer.Write([]string{x.ID, x.Address, x.Domain, x.Status, x.Source, x.CreatedAt, x.LastUsedAt, strconv.Itoa(x.ReceivedCount), strconv.FormatBool(x.IsTest)})
			}
			writer.Flush()
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": doc.Entries})
		return
	}
	direction := ""
	if kind == "sends" {
		direction = "out"
	}
	events, _, err := a.historyEventsFiltered(r, direction)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "导出失败"})
		return
	}
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=history.csv")
		writer := csv.NewWriter(w)
		_ = writer.Write([]string{"id", "direction", "event_at", "address", "from", "to", "subject", "status", "classification", "is_test", "availability"})
		for _, x := range events {
			_ = writer.Write([]string{x.ID, x.Direction, x.EventAt, x.Address, x.From, x.To, x.Subject, x.Status, x.Classification, strconv.FormatBool(x.IsTest), x.Availability})
		}
		writer.Flush()
		return
	}
	items := make([]map[string]any, 0, len(events))
	for _, x := range events {
		items = append(items, historyEventPublic(x))
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": items})
}

func (a *App) recentHistoryRows() []map[string]any {
	a.historyMu.Lock()
	doc, err := a.loadHistoryEventsLocked()
	a.historyMu.Unlock()
	if err != nil {
		return []map[string]any{}
	}
	settings := a.loadHistorySettings()
	events := make([]HistoryEvent, 0, len(doc.Events))
	for _, event := range doc.Events {
		if event.IsTest && settings.HideTest {
			continue
		}
		if event.Classification == "bounce" && settings.HideBounce {
			continue
		}
		if historyEventTime(event).IsZero() {
			continue
		}
		events = append(events, event)
	}
	sort.SliceStable(events, func(i, j int) bool { return historyEventTime(events[i]).After(historyEventTime(events[j])) })
	if len(events) > 20 {
		events = events[:20]
	}
	rows := make([]map[string]any, 0, len(events))
	for _, event := range events {
		rows = append(rows, map[string]any{"type": event.Direction, "mtime": historyEventTime(event).Local().Format("01-02 15:04:05"), "from": event.From, "to": event.To, "subject": event.Subject, "date": event.EventAt, "size": event.Size, "path": event.RawRef, "status": event.Status, "history_id": event.ID, "availability": event.Availability, "is_test": event.IsTest, "classification": event.Classification})
	}
	return rows
}
