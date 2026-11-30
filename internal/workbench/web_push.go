package workbench

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const webPushSchema = `
	CREATE TABLE push_subscriptions (
		subscription_id TEXT NOT NULL PRIMARY KEY,
		endpoint TEXT NOT NULL UNIQUE,
		p256dh TEXT NOT NULL,
		auth TEXT NOT NULL,
		created_at TEXT NOT NULL
	);
	PRAGMA user_version = 68;
`

const webPushDeliveriesSchema = `
	ALTER TABLE push_subscriptions ADD COLUMN active INTEGER NOT NULL DEFAULT 1;
	CREATE TABLE web_push_deliveries (
		delivery_id TEXT NOT NULL PRIMARY KEY,
		project_id TEXT NOT NULL REFERENCES projects(project_id) ON DELETE CASCADE,
		subscription_id TEXT NOT NULL REFERENCES push_subscriptions(subscription_id) ON DELETE CASCADE,
		event_key TEXT NOT NULL,
		payload_json TEXT NOT NULL,
		status TEXT NOT NULL CHECK (status IN ('PENDING', 'SENT', 'FAILED', 'EXPIRED')),
		attempts INTEGER NOT NULL DEFAULT 0,
		http_status INTEGER NOT NULL DEFAULT 0,
		last_error TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		delivered_at TEXT NOT NULL DEFAULT '',
		UNIQUE (subscription_id, event_key)
	);
	CREATE INDEX web_push_deliveries_project ON web_push_deliveries(project_id, created_at DESC);
	CREATE INDEX web_push_deliveries_status ON web_push_deliveries(status, updated_at ASC);
	PRAGMA user_version = 70;
`

const (
	webPushConfigPath        = "/api/v1/push/config"
	webPushSubscriptionsPath = "/api/v1/push/subscriptions"
	maxPushSubscriptions     = 1000
	maxPushEndpointBytes     = 2048

	webPushDeliveryPending = "PENDING"
	webPushDeliverySent    = "SENT"
	webPushDeliveryFailed  = "FAILED"
	webPushDeliveryExpired = "EXPIRED"

	defaultWebPushMaxAttempts  = 3
	defaultWebPushRetryBackoff = 150 * time.Millisecond
	defaultWebPushHTTPTimeout  = 10 * time.Second
	defaultPushDeliveryLimit   = 50
	maxPushDeliveryLimit       = 200
)

var errPushSubscriptionLimit = errors.New("push subscription limit reached")

type webPushConfig struct {
	PublicKey     string
	PrivateKey    string
	Subject       string
	HTTPClient    *http.Client
	fixtureClient bool
	MaxAttempts   int
	RetryBackoff  time.Duration
}

type webPushDispatcher struct {
	mu      sync.Mutex
	cfg     webPushConfig
	ctx     context.Context
	cancel  context.CancelFunc
	wake    chan struct{}
	started bool
	wg      sync.WaitGroup
}

type webPush struct {
	store      *Store
	publicKey  string
	privateKey string
	subject    string
}

type pushDeliveryStats struct {
	Pending int `json:"pending"`
	Sent    int `json:"sent"`
	Failed  int `json:"failed"`
	Expired int `json:"expired"`
}

type pushConfigResponse struct {
	Supported         bool               `json:"supported"`
	VAPIDConfigured   bool               `json:"vapidConfigured"`
	PublicKey         string             `json:"publicKey,omitempty"`
	SubscriptionCount int                `json:"subscriptionCount"`
	DeliveryStats     *pushDeliveryStats `json:"deliveryStats,omitempty"`
}

type pushSubscriptionRecord struct {
	SubscriptionID string `json:"subscriptionId"`
	Endpoint       string `json:"endpoint"`
	Active         bool   `json:"active"`
	CreatedAt      string `json:"createdAt"`
}

type pushDeliveryRecord struct {
	DeliveryID     string          `json:"deliveryId"`
	ProjectID      string          `json:"projectId"`
	SubscriptionID string          `json:"subscriptionId"`
	EventKey       string          `json:"eventKey"`
	Payload        json.RawMessage `json:"payload"`
	Status         string          `json:"status"`
	Attempts       int             `json:"attempts"`
	HTTPStatus     int             `json:"httpStatus"`
	LastError      string          `json:"lastError,omitempty"`
	CreatedAt      string          `json:"createdAt"`
	UpdatedAt      string          `json:"updatedAt"`
	DeliveredAt    string          `json:"deliveredAt,omitempty"`
}

type pushSubscriptionsStatusResponse struct {
	Subscriptions []pushSubscriptionRecord `json:"subscriptions"`
	Deliveries    []pushDeliveryRecord     `json:"deliveries"`
	DeliveryStats pushDeliveryStats        `json:"deliveryStats"`
}

type pushSubscriptionInput struct {
	Endpoint string `json:"endpoint"`
	P256dh   string `json:"p256dh,omitempty"`
	Auth     string `json:"auth,omitempty"`
	Keys     *struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys,omitempty"`
}

func (p webPush) register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+webPushConfigPath, p.handleGetConfig)
	mux.HandleFunc(webPushConfigPath, methodNotAllowed("GET, HEAD"))
	mux.HandleFunc("GET "+webPushSubscriptionsPath, p.handleListSubscriptionsAndDeliveries)
	mux.HandleFunc("POST "+webPushSubscriptionsPath, p.handleUpsertSubscription)
	mux.HandleFunc("DELETE "+webPushSubscriptionsPath, p.handleDeleteSubscription)
	mux.HandleFunc(webPushSubscriptionsPath, methodNotAllowed("GET, HEAD, POST, DELETE"))
}

func (p webPush) vapidConfigured() bool {
	return isVAPIDConfigured(p.publicKey, p.privateKey, p.subject)
}

func isVAPIDConfigured(publicKey, privateKey, subject string) bool {
	pub := strings.TrimSpace(publicKey)
	priv := strings.TrimSpace(privateKey)
	subj := strings.TrimSpace(subject)
	if pub == "" || priv == "" || subj == "" {
		return false
	}
	if !validPushKeyToken(pub, 16, 512) || strings.ContainsFunc(priv, unicode.IsControl) {
		return false
	}
	return validVAPIDSubject(subj)
}

func validVAPIDSubject(subject string) bool {
	if len(subject) == 0 || len(subject) > 512 || strings.ContainsFunc(subject, unicode.IsControl) {
		return false
	}
	lower := strings.ToLower(subject)
	if strings.HasPrefix(lower, "mailto:") {
		addr := strings.TrimSpace(subject[len("mailto:"):])
		return addr != "" && strings.Contains(addr, "@")
	}
	u, err := url.Parse(subject)
	return err == nil && strings.EqualFold(u.Scheme, "https") && u.Host != "" && u.User == nil
}

func validPushEndpoint(raw string) (string, bool) {
	endpoint := strings.TrimSpace(raw)
	if endpoint == "" || len(endpoint) > maxPushEndpointBytes || strings.ContainsFunc(endpoint, unicode.IsControl) {
		return "", false
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.User != nil || parsed.Hostname() == "" {
		return "", false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "https":
		return endpoint, true
	case "http":
		if isLoopbackHost(parsed.Host) {
			return endpoint, true
		}
		return "", false
	default:
		return "", false
	}
}

func webPushDeliveryEndpoint(raw string, fixtureClient bool) (string, bool) {
	endpoint, ok := validPushEndpoint(raw)
	if !ok || strings.Contains(endpoint, "#") {
		return "", false
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", false
	}
	if fixtureClient && isLoopbackHost(u.Host) {
		return endpoint, true
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme != "https" || (!strings.EqualFold(u.Host, host) && !strings.EqualFold(u.Host, host+":443")) {
		return "", false
	}
	switch host {
	case "fcm.googleapis.com", "jmt17.google.com", "updates.push.services.mozilla.com":
		return endpoint, true
	}
	// Apple APNs and Microsoft WNS use service-owned subdomains.
	if strings.HasSuffix(host, ".push.apple.com") || strings.HasSuffix(host, ".notify.windows.com") {
		return endpoint, true
	}
	return "", false
}

var webPushNonPublicRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var webPushIPv6Global = netip.MustParsePrefix("2000::/3")

func publicWebPushAddress(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || (addr.Is6() && !webPushIPv6Global.Contains(addr)) {
		return false
	}
	for _, prefix := range webPushNonPublicRanges {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

func newWebPushHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: defaultWebPushHTTPTimeout}
	return &http.Client{
		Timeout:       defaultWebPushHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			ForceAttemptHTTP2: true,
			IdleConnTimeout:   90 * time.Second,
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(address)
				if err != nil {
					return nil, err
				}
				addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
				if err != nil {
					return nil, err
				}
				for _, addr := range addrs {
					if !publicWebPushAddress(addr) {
						return nil, errors.New("push service resolved to a non-public address")
					}
				}
				// Connect to the addresses just validated; TLS still authenticates the push hostname.
				for _, addr := range addrs {
					conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(addr.String(), port))
					if dialErr == nil {
						return conn, nil
					}
				}
				return nil, errors.New("unable to connect to the push service")
			},
		},
	}
}

func validPushKeyToken(value string, minLen, maxLen int) bool {
	value = strings.TrimSpace(value)
	if len(value) < minLen || len(value) > maxLen {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '+' || c == '/' || c == '=' {
			continue
		}
		return false
	}
	return true
}

func (p webPush) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	count, err := p.store.countPushSubscriptions(r.Context())
	if err != nil {
		writeStoreError(w, "count push subscriptions", err)
		return
	}
	stats, err := p.store.readPushDeliveryStats(r.Context())
	if err != nil {
		writeStoreError(w, "read push delivery stats", err)
		return
	}
	resp := pushConfigResponse{
		Supported:         true,
		VAPIDConfigured:   p.vapidConfigured(),
		SubscriptionCount: count,
		DeliveryStats:     &stats,
	}
	if resp.VAPIDConfigured {
		resp.PublicKey = strings.TrimSpace(p.publicKey)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (p webPush) handleListSubscriptionsAndDeliveries(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()
	projectID := strings.TrimSpace(query.Get("projectId"))
	limit := defaultPushDeliveryLimit
	if rawLimit := strings.TrimSpace(query.Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed < 1 || parsed > maxPushDeliveryLimit {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "limit 必须为 1 至 200 之间的整数。")
			return
		}
		limit = parsed
	}
	subs, err := p.store.listPushSubscriptions(ctx)
	if err != nil {
		writeStoreError(w, "list push subscriptions", err)
		return
	}
	deliveries, err := p.store.listPushDeliveries(ctx, projectID, limit)
	if err != nil {
		writeStoreError(w, "list push deliveries", err)
		return
	}
	stats, err := p.store.readPushDeliveryStats(ctx)
	if err != nil {
		writeStoreError(w, "read push delivery stats", err)
		return
	}
	writeJSON(w, http.StatusOK, pushSubscriptionsStatusResponse{
		Subscriptions: subs,
		Deliveries:    deliveries,
		DeliveryStats: stats,
	})
}

func (p webPush) handleUpsertSubscription(w http.ResponseWriter, r *http.Request) {
	var input pushSubscriptionInput
	if !readJSON(w, r, &input, 16<<10) {
		return
	}
	p.store.push.mu.Lock()
	fixtureClient := p.store.push.cfg.fixtureClient
	p.store.push.mu.Unlock()
	endpoint, ok := webPushDeliveryEndpoint(input.Endpoint, fixtureClient)
	if !ok {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "推送订阅端点必须是受支持的浏览器推送服务的 HTTPS 地址。")
		return
	}
	p256dh := strings.TrimSpace(input.P256dh)
	auth := strings.TrimSpace(input.Auth)
	if input.Keys != nil {
		kp := strings.TrimSpace(input.Keys.P256dh)
		ka := strings.TrimSpace(input.Keys.Auth)
		if p256dh != "" && kp != "" && p256dh != kp {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "推送订阅密钥 p256dh 字段冲突。")
			return
		}
		if auth != "" && ka != "" && auth != ka {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "推送订阅密钥 auth 字段冲突。")
			return
		}
		if p256dh == "" {
			p256dh = kp
		}
		if auth == "" {
			auth = ka
		}
	}
	if _, _, err := parseWebPushSubscriptionKeys(p256dh, auth); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请提供有效的浏览器推送加密密钥（p256dh 与 auth）。")
		return
	}

	record, created, err := p.store.upsertPushSubscription(r.Context(), endpoint, p256dh, auth)
	if errors.Is(err, errPushSubscriptionLimit) {
		writeError(w, http.StatusConflict, "PUSH_SUBSCRIPTION_LIMIT", "已登记的推送订阅数量已达上限，请先清理不再使用的订阅。")
		return
	}
	if err != nil {
		writeStoreError(w, "upsert push subscription", err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, record)
}

func (p webPush) handleDeleteSubscription(w http.ResponseWriter, r *http.Request) {
	var rawEndpoint string
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))), "application/json") {
		var body struct {
			Endpoint string `json:"endpoint"`
		}
		if !readJSON(w, r, &body, 8<<10) {
			return
		}
		rawEndpoint = body.Endpoint
	} else {
		rawEndpoint = r.URL.Query().Get("endpoint")
	}
	endpoint, ok := validPushEndpoint(rawEndpoint)
	if !ok {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请提供有效的待取消推送订阅端点。")
		return
	}
	removed, count, err := p.store.deletePushSubscription(r.Context(), endpoint)
	if err != nil {
		writeStoreError(w, "delete push subscription", err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Removed           bool `json:"removed"`
		SubscriptionCount int  `json:"subscriptionCount"`
	}{Removed: removed, SubscriptionCount: count})
}

func (s *Store) countPushSubscriptions(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM push_subscriptions WHERE active = 1`).Scan(&count)
	return count, err
}

func (s *Store) listPushSubscriptions(ctx context.Context) ([]pushSubscriptionRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT subscription_id, endpoint, active, created_at FROM push_subscriptions ORDER BY created_at DESC, subscription_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	subs := make([]pushSubscriptionRecord, 0)
	for rows.Next() {
		var rec pushSubscriptionRecord
		var active int
		if err := rows.Scan(&rec.SubscriptionID, &rec.Endpoint, &active, &rec.CreatedAt); err != nil {
			return nil, err
		}
		rec.Active = active != 0
		subs = append(subs, rec)
	}
	return subs, rows.Err()
}

func (s *Store) readPushDeliveryStats(ctx context.Context) (pushDeliveryStats, error) {
	var stats pushDeliveryStats
	rows, err := s.db.QueryContext(ctx, `SELECT status, COUNT(*) FROM web_push_deliveries GROUP BY status`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table: web_push_deliveries") {
			return stats, nil
		}
		return stats, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return stats, err
		}
		switch status {
		case webPushDeliveryPending:
			stats.Pending = count
		case webPushDeliverySent:
			stats.Sent = count
		case webPushDeliveryFailed:
			stats.Failed = count
		case webPushDeliveryExpired:
			stats.Expired = count
		}
	}
	return stats, rows.Err()
}

func (s *Store) listPushDeliveries(ctx context.Context, projectID string, limit int) ([]pushDeliveryRecord, error) {
	query := `SELECT delivery_id, project_id, subscription_id, event_key, payload_json, status, attempts, http_status, last_error, created_at, updated_at, delivered_at
		FROM web_push_deliveries`
	args := make([]any, 0, 2)
	if projectID != "" {
		query += ` WHERE project_id = ?`
		args = append(args, projectID)
	}
	query += ` ORDER BY created_at DESC, delivery_id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		if strings.Contains(err.Error(), "no such table: web_push_deliveries") {
			return make([]pushDeliveryRecord, 0), nil
		}
		return nil, err
	}
	defer rows.Close()
	items := make([]pushDeliveryRecord, 0)
	for rows.Next() {
		var rec pushDeliveryRecord
		var payload string
		if err := rows.Scan(&rec.DeliveryID, &rec.ProjectID, &rec.SubscriptionID, &rec.EventKey, &payload,
			&rec.Status, &rec.Attempts, &rec.HTTPStatus, &rec.LastError, &rec.CreatedAt, &rec.UpdatedAt, &rec.DeliveredAt); err != nil {
			return nil, err
		}
		if strings.TrimSpace(payload) == "" || !json.Valid([]byte(payload)) {
			payload = "{}"
		}
		rec.Payload = json.RawMessage(payload)
		items = append(items, rec)
	}
	return items, rows.Err()
}

func (s *Store) upsertPushSubscription(ctx context.Context, endpoint, p256dh, auth string) (pushSubscriptionRecord, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return pushSubscriptionRecord{}, false, err
	}
	defer tx.Rollback()

	var existing pushSubscriptionRecord
	var existingP256dh, existingAuth string
	var active int
	err = tx.QueryRowContext(ctx,
		`SELECT subscription_id, endpoint, p256dh, auth, active, created_at FROM push_subscriptions WHERE endpoint = ?`,
		endpoint,
	).Scan(&existing.SubscriptionID, &existing.Endpoint, &existingP256dh, &existingAuth, &active, &existing.CreatedAt)
	if err == nil {
		if existingP256dh != p256dh || existingAuth != auth || active == 0 {
			if _, err := tx.ExecContext(ctx,
				`UPDATE push_subscriptions SET p256dh = ?, auth = ?, active = 1 WHERE endpoint = ?`,
				p256dh, auth, endpoint,
			); err != nil {
				return pushSubscriptionRecord{}, false, err
			}
		}
		existing.Active = true
		if err := tx.Commit(); err != nil {
			return pushSubscriptionRecord{}, false, err
		}
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return pushSubscriptionRecord{}, false, err
	}

	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM push_subscriptions WHERE active = 1`).Scan(&count); err != nil {
		return pushSubscriptionRecord{}, false, err
	}
	if count >= maxPushSubscriptions {
		return pushSubscriptionRecord{}, false, errPushSubscriptionLimit
	}

	record := pushSubscriptionRecord{
		SubscriptionID: rand.Text(),
		Endpoint:       endpoint,
		Active:         true,
		CreatedAt:      time.Now().UTC().Format(createdAtLayout),
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO push_subscriptions (subscription_id, endpoint, p256dh, auth, active, created_at) VALUES (?, ?, ?, ?, 1, ?)`,
		record.SubscriptionID, record.Endpoint, p256dh, auth, record.CreatedAt,
	); err != nil {
		return pushSubscriptionRecord{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return pushSubscriptionRecord{}, false, err
	}
	return record, true, nil
}

func (s *Store) deletePushSubscription(ctx context.Context, endpoint string) (bool, int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ?`, endpoint)
	if err != nil {
		return false, 0, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, 0, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM push_subscriptions WHERE active = 1`).Scan(&count); err != nil {
		return false, 0, err
	}
	if err := tx.Commit(); err != nil {
		return false, 0, err
	}
	return affected > 0, count, nil
}

func (s *Store) configureWebPush(cfg webPushConfig) {
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = defaultWebPushMaxAttempts
	}
	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = defaultWebPushRetryBackoff
	}
	cfg.fixtureClient = cfg.HTTPClient != nil
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = newWebPushHTTPClient()
	} else {
		client := *cfg.HTTPClient
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		cfg.HTTPClient = &client
	}

	s.push.mu.Lock()
	s.push.cfg = cfg
	if !s.push.started {
		s.push.ctx, s.push.cancel = context.WithCancel(context.Background())
		s.push.wake = make(chan struct{}, 1)
		s.push.started = true
		s.push.wg.Add(1)
		go s.runWebPushWorker(s.push.ctx, s.push.wake)
	}
	wake := s.push.wake
	s.push.mu.Unlock()

	select {
	case wake <- struct{}{}:
	default:
	}
}

func (s *Store) closeWebPush() {
	s.push.mu.Lock()
	cancel := s.push.cancel
	started := s.push.started
	s.push.started = false
	s.push.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if started {
		s.push.wg.Wait()
	}
}

func (s *Store) signalWebPushWorker() {
	s.push.mu.Lock()
	started := s.push.started
	wake := s.push.wake
	s.push.mu.Unlock()
	if !started || wake == nil {
		return
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (s *Store) enqueueWebPush(ctx context.Context, projectID, eventKey string, payload map[string]any) (int, error) {
	if projectID == "" || eventKey == "" {
		return 0, nil
	}
	encoded := "{}"
	if len(payload) > 0 {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, err
		}
		encoded = string(raw)
	}

	rows, err := s.db.QueryContext(ctx, `SELECT subscription_id FROM push_subscriptions WHERE active = 1`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table: push_subscriptions") || strings.Contains(err.Error(), "no such column: active") {
			return 0, nil
		}
		return 0, err
	}
	var subIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, err
		}
		subIDs = append(subIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if len(subIDs) == 0 {
		return 0, nil
	}

	now := time.Now().UTC().Format(createdAtLayout)
	inserted := 0
	for _, subID := range subIDs {
		res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO web_push_deliveries
			(delivery_id, project_id, subscription_id, event_key, payload_json, status, attempts, http_status, last_error, created_at, updated_at, delivered_at)
			VALUES (?, ?, ?, ?, ?, ?, 0, 0, '', ?, ?, '')`,
			rand.Text(), projectID, subID, eventKey, encoded, webPushDeliveryPending, now, now)
		if err != nil {
			if strings.Contains(err.Error(), "no such table: web_push_deliveries") {
				return 0, nil
			}
			return inserted, err
		}
		if affected, err := res.RowsAffected(); err == nil && affected > 0 {
			inserted += int(affected)
		}
	}
	if inserted > 0 {
		s.signalWebPushWorker()
	}
	return inserted, nil
}

func webPushProjectURL(projectID, target, entityID string) string {
	query := url.Values{"project": {projectID}, target: {entityID}}
	if target == "scriptRun" {
		query.Set("tab", "compute")
	}
	return "/?" + query.Encode()
}

func (s *Store) notifyWebPushAfterTaskFinish(ctx context.Context, projectID string, task Task, status string) {
	if task.workflowRunID != "" {
		var wfStatus, workflowKey string
		var revision int
		err := s.db.QueryRowContext(ctx, `SELECT status, workflow_key, revision FROM workflow_runs WHERE run_id = ?`, task.workflowRunID).
			Scan(&wfStatus, &workflowKey, &revision)
		if err != nil {
			return
		}
		switch wfStatus {
		case workflowWaiting, workflowWaitingTopic, workflowRangeCompleted, workflowDone, taskFailed:
			eventKey := fmt.Sprintf("workflow:%s:%s:%d", task.workflowRunID, wfStatus, revision)
			_, _ = s.enqueueWebPush(ctx, projectID, eventKey, map[string]any{
				"kind":        projectEventWorkflowStep,
				"projectId":   projectID,
				"entityId":    task.workflowRunID,
				"url":         webPushProjectURL(projectID, "workflowRun", task.workflowRunID),
				"workflowKey": workflowKey,
				"status":      wfStatus,
				"title":       "工作流状态更新",
				"body":        fmt.Sprintf("工作流 %s 当前状态：%s", workflowKey, wfStatus),
			})
		}
		return
	}
	if status == taskSucceeded || status == taskFailed {
		eventKey := fmt.Sprintf("task:%s:%s", task.TaskID, status)
		_, _ = s.enqueueWebPush(ctx, projectID, eventKey, map[string]any{
			"kind":      projectEventTaskUpdated,
			"projectId": projectID,
			"entityId":  task.TaskID,
			"url":       webPushProjectURL(projectID, "task", task.TaskID),
			"taskKind":  task.Kind,
			"status":    status,
			"title":     "研究任务状态更新",
			"body":      fmt.Sprintf("任务状态已更新为 %s", status),
		})
	}
}

func (s *Store) notifyWebPushScriptRun(ctx context.Context, projectID, runID, scriptPath, status string) {
	eventKey := fmt.Sprintf("script:%s:%s", runID, status)
	_, _ = s.enqueueWebPush(ctx, projectID, eventKey, map[string]any{
		"kind":       projectEventScriptUpdated,
		"projectId":  projectID,
		"entityId":   runID,
		"url":        webPushProjectURL(projectID, "scriptRun", runID),
		"scriptPath": scriptPath,
		"status":     status,
		"title":      "受限脚本运行更新",
		"body":       fmt.Sprintf("受限脚本 %s 状态已更新为 %s", scriptPath, status),
	})
}

func (s *Store) runWebPushWorker(ctx context.Context, wake <-chan struct{}) {
	defer s.push.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			_ = s.dispatchWebPushDeliveries(ctx)
		}
	}
}

type pendingPushDelivery struct {
	deliveryID     string
	subscriptionID string
	endpoint       string
	p256dh         string
	auth           string
	active         bool
	payloadJSON    string
	attempts       int
}

func (s *Store) dispatchWebPushDeliveries(ctx context.Context) error {
	s.push.mu.Lock()
	cfg := s.push.cfg
	s.push.mu.Unlock()
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = newWebPushHTTPClient()
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = defaultWebPushMaxAttempts
	}
	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = defaultWebPushRetryBackoff
	}

	rows, err := s.db.QueryContext(ctx, `SELECT d.delivery_id, d.subscription_id, s.endpoint, s.p256dh, s.auth, s.active, d.payload_json, d.attempts
		FROM web_push_deliveries d
		JOIN push_subscriptions s ON s.subscription_id = d.subscription_id
		WHERE d.status = ?
		ORDER BY d.created_at ASC, d.delivery_id ASC`, webPushDeliveryPending)
	if err != nil {
		return err
	}
	var pending []pendingPushDelivery
	for rows.Next() {
		var item pendingPushDelivery
		var active int
		if err := rows.Scan(&item.deliveryID, &item.subscriptionID, &item.endpoint, &item.p256dh, &item.auth, &active, &item.payloadJSON, &item.attempts); err != nil {
			_ = rows.Close()
			return err
		}
		item.active = active != 0
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	for _, item := range pending {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.deliverOneWebPush(ctx, cfg, item)
	}
	return nil
}

func (s *Store) deliverOneWebPush(ctx context.Context, cfg webPushConfig, item pendingPushDelivery) {
	nowStr := func() string { return time.Now().UTC().Format(createdAtLayout) }
	if !item.active {
		_, _ = s.db.ExecContext(ctx, `UPDATE web_push_deliveries
			SET status = ?, last_error = 'subscription inactive', updated_at = ?
			WHERE delivery_id = ?`, webPushDeliveryExpired, nowStr(), item.deliveryID)
		return
	}

	fail := func(message string) {
		_, _ = s.db.ExecContext(ctx, `UPDATE web_push_deliveries
			SET status = ?, attempts = attempts + 1, http_status = 0, last_error = ?, updated_at = ?
			WHERE delivery_id = ?`, webPushDeliveryFailed, message, nowStr(), item.deliveryID)
	}
	endpoint, ok := webPushDeliveryEndpoint(item.endpoint, cfg.fixtureClient)
	if !ok {
		fail("unsupported browser push endpoint")
		return
	}
	payload, err := encryptWebPushPayload([]byte(item.payloadJSON), item.p256dh, item.auth)
	if err != nil {
		fail(err.Error())
		return
	}

	var authHeader string
	if isVAPIDConfigured(cfg.PublicKey, cfg.PrivateKey, cfg.Subject) {
		authHeader, err = signVAPIDAuthHeader(endpoint, cfg.Subject, cfg.PublicKey, cfg.PrivateKey, time.Now().UTC())
		if err != nil {
			fail(err.Error())
			return
		}
	}

	attempts := item.attempts
	for attempt := 1; attempt <= cfg.MaxAttempts; attempt++ {
		if ctx.Err() != nil {
			return
		}
		attempts++
		reqCtx, cancel := context.WithTimeout(ctx, defaultWebPushHTTPTimeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			cancel()
			_, _ = s.db.ExecContext(ctx, `UPDATE web_push_deliveries
				SET status = ?, attempts = ?, last_error = ?, updated_at = ?
				WHERE delivery_id = ?`, webPushDeliveryFailed, attempts, err.Error(), nowStr(), item.deliveryID)
			return
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Content-Encoding", "aes128gcm")
		req.Header.Set("TTL", "86400")
		req.Header.Set("Urgency", "normal")
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}

		resp, reqErr := cfg.HTTPClient.Do(req)
		if reqErr != nil {
			cancel()
			status := webPushDeliveryPending
			if attempt >= cfg.MaxAttempts {
				status = webPushDeliveryFailed
			}
			_, _ = s.db.ExecContext(ctx, `UPDATE web_push_deliveries
				SET status = ?, attempts = ?, http_status = 0, last_error = ?, updated_at = ?
				WHERE delivery_id = ?`, status, attempts, reqErr.Error(), nowStr(), item.deliveryID)
			if attempt < cfg.MaxAttempts && sleepWithContext(ctx, cfg.RetryBackoff*time.Duration(attempt)) {
				continue
			}
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		_ = resp.Body.Close()
		cancel()

		ts := nowStr()
		code := resp.StatusCode
		switch {
		case code >= 200 && code < 300:
			_, _ = s.db.ExecContext(ctx, `UPDATE web_push_deliveries
				SET status = ?, attempts = ?, http_status = ?, last_error = '', updated_at = ?, delivered_at = ?
				WHERE delivery_id = ?`, webPushDeliverySent, attempts, code, ts, ts, item.deliveryID)
			return
		case code == http.StatusNotFound || code == http.StatusGone:
			_, _ = s.db.ExecContext(ctx, `UPDATE push_subscriptions SET active = 0 WHERE subscription_id = ?`, item.subscriptionID)
			_, _ = s.db.ExecContext(ctx, `UPDATE web_push_deliveries
				SET status = ?, attempts = ?, http_status = ?, last_error = ?, updated_at = ?
				WHERE delivery_id = ?`, webPushDeliveryExpired, attempts, code, fmt.Sprintf("push endpoint returned HTTP %d", code), ts, item.deliveryID)
			return
		case code == http.StatusTooManyRequests || code >= 500:
			status := webPushDeliveryPending
			if attempt >= cfg.MaxAttempts {
				status = webPushDeliveryFailed
			}
			_, _ = s.db.ExecContext(ctx, `UPDATE web_push_deliveries
				SET status = ?, attempts = ?, http_status = ?, last_error = ?, updated_at = ?
				WHERE delivery_id = ?`, status, attempts, code, fmt.Sprintf("push endpoint returned HTTP %d", code), ts, item.deliveryID)
			if attempt < cfg.MaxAttempts && sleepWithContext(ctx, cfg.RetryBackoff*time.Duration(attempt)) {
				continue
			}
			return
		default:
			_, _ = s.db.ExecContext(ctx, `UPDATE web_push_deliveries
				SET status = ?, attempts = ?, http_status = ?, last_error = ?, updated_at = ?
				WHERE delivery_id = ?`, webPushDeliveryFailed, attempts, code, fmt.Sprintf("push endpoint returned HTTP %d", code), ts, item.deliveryID)
			return
		}
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func parseVAPIDPrivateKey(raw string) (*ecdsa.PrivateKey, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("empty VAPID private key")
	}
	if strings.HasPrefix(trimmed, "-----BEGIN") {
		block, _ := pem.Decode([]byte(trimmed))
		if block == nil {
			return nil, errors.New("invalid PEM VAPID private key")
		}
		if ecKey, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
			if ecKey.Curve != elliptic.P256() {
				return nil, errors.New("VAPID private key must use P-256 curve")
			}
			return ecKey, nil
		}
		pkcs8Key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse PEM VAPID private key: %w", err)
		}
		ecKey, ok := pkcs8Key.(*ecdsa.PrivateKey)
		if !ok || ecKey.Curve != elliptic.P256() {
			return nil, errors.New("VAPID private key must be P-256 ECDSA")
		}
		return ecKey, nil
	}

	var rawBytes []byte
	var err error
	for _, enc := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding} {
		rawBytes, err = enc.DecodeString(trimmed)
		if err == nil {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("decode VAPID private key: %w", err)
	}
	if len(rawBytes) != 32 {
		return nil, fmt.Errorf("VAPID private key must be 32 raw P-256 bytes, got %d", len(rawBytes))
	}
	curve := elliptic.P256()
	d := new(big.Int).SetBytes(rawBytes)
	if d.Sign() <= 0 || d.Cmp(curve.Params().N) >= 0 {
		return nil, errors.New("VAPID private key scalar out of range")
	}
	x, y := curve.ScalarBaseMult(rawBytes)
	return &ecdsa.PrivateKey{
		PublicKey: ecdsa.PublicKey{Curve: curve, X: x, Y: y},
		D:         d,
	}, nil
}

func signVAPIDAuthHeader(endpoint, subject, publicKey, privateKey string, now time.Time) (string, error) {
	priv, err := parseVAPIDPrivateKey(privateKey)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("invalid push endpoint URL for VAPID audience")
	}
	host := strings.ToLower(u.Host)
	// RFC 8292 binds the JWT to the serialized origin, which omits the default port.
	if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
		host = strings.TrimSuffix(host, ":"+u.Port())
	}
	aud := u.Scheme + "://" + host
	headerJSON, err := json.Marshal(struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
	}{Typ: "JWT", Alg: "ES256"})
	if err != nil {
		return "", err
	}
	claimsJSON, err := json.Marshal(struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}{Aud: aud, Exp: now.Add(12 * time.Hour).Unix(), Sub: strings.TrimSpace(subject)})
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign VAPID JWT: %w", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	jwt := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	return fmt.Sprintf("vapid t=%s, k=%s", jwt, strings.TrimSpace(publicKey)), nil
}
