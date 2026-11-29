package workbench

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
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

const (
	webPushConfigPath        = "/api/v1/push/config"
	webPushSubscriptionsPath = "/api/v1/push/subscriptions"
	maxPushSubscriptions     = 1000
	maxPushEndpointBytes     = 2048
)

var errPushSubscriptionLimit = errors.New("push subscription limit reached")

type webPush struct {
	store      *Store
	publicKey  string
	privateKey string
	subject    string
}

type pushConfigResponse struct {
	Supported         bool   `json:"supported"`
	VAPIDConfigured   bool   `json:"vapidConfigured"`
	PublicKey         string `json:"publicKey,omitempty"`
	SubscriptionCount int    `json:"subscriptionCount"`
}

type pushSubscriptionRecord struct {
	SubscriptionID string `json:"subscriptionId"`
	Endpoint       string `json:"endpoint"`
	CreatedAt      string `json:"createdAt"`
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
	mux.HandleFunc("POST "+webPushSubscriptionsPath, p.handleUpsertSubscription)
	mux.HandleFunc("DELETE "+webPushSubscriptionsPath, p.handleDeleteSubscription)
	mux.HandleFunc(webPushSubscriptionsPath, methodNotAllowed("POST, DELETE"))
}

func (p webPush) vapidConfigured() bool {
	pub := strings.TrimSpace(p.publicKey)
	priv := strings.TrimSpace(p.privateKey)
	subj := strings.TrimSpace(p.subject)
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
	resp := pushConfigResponse{
		Supported:         true,
		VAPIDConfigured:   p.vapidConfigured(),
		SubscriptionCount: count,
	}
	if resp.VAPIDConfigured {
		resp.PublicKey = strings.TrimSpace(p.publicKey)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (p webPush) handleUpsertSubscription(w http.ResponseWriter, r *http.Request) {
	var input pushSubscriptionInput
	if !readJSON(w, r, &input, 16<<10) {
		return
	}
	endpoint, ok := validPushEndpoint(input.Endpoint)
	if !ok {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "推送订阅端点必须是有效的 HTTPS（或本机回环）地址。")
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
	if !validPushKeyToken(p256dh, 16, 512) || !validPushKeyToken(auth, 8, 256) {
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
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM push_subscriptions`).Scan(&count)
	return count, err
}

func (s *Store) upsertPushSubscription(ctx context.Context, endpoint, p256dh, auth string) (pushSubscriptionRecord, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return pushSubscriptionRecord{}, false, err
	}
	defer tx.Rollback()

	var existing pushSubscriptionRecord
	var existingP256dh, existingAuth string
	err = tx.QueryRowContext(ctx,
		`SELECT subscription_id, endpoint, p256dh, auth, created_at FROM push_subscriptions WHERE endpoint = ?`,
		endpoint,
	).Scan(&existing.SubscriptionID, &existing.Endpoint, &existingP256dh, &existingAuth, &existing.CreatedAt)
	if err == nil {
		if existingP256dh != p256dh || existingAuth != auth {
			if _, err := tx.ExecContext(ctx,
				`UPDATE push_subscriptions SET p256dh = ?, auth = ? WHERE endpoint = ?`,
				p256dh, auth, endpoint,
			); err != nil {
				return pushSubscriptionRecord{}, false, err
			}
		}
		if err := tx.Commit(); err != nil {
			return pushSubscriptionRecord{}, false, err
		}
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return pushSubscriptionRecord{}, false, err
	}

	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM push_subscriptions`).Scan(&count); err != nil {
		return pushSubscriptionRecord{}, false, err
	}
	if count >= maxPushSubscriptions {
		return pushSubscriptionRecord{}, false, errPushSubscriptionLimit
	}

	record := pushSubscriptionRecord{
		SubscriptionID: rand.Text(),
		Endpoint:       endpoint,
		CreatedAt:      time.Now().UTC().Format(createdAtLayout),
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO push_subscriptions (subscription_id, endpoint, p256dh, auth, created_at) VALUES (?, ?, ?, ?, ?)`,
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
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM push_subscriptions`).Scan(&count); err != nil {
		return false, 0, err
	}
	if err := tx.Commit(); err != nil {
		return false, 0, err
	}
	return affected > 0, count, nil
}
