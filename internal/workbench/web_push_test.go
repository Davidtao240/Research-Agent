package workbench

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestWebPushConfigSubscriptionsAndMigrationV68(t *testing.T) {
	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const (
		fixturePub  = "BEl62iUYgUivxIkv69yViEuiBIa-Ib9-SkvMeAtA3LFgDzkrxZJjSgSnfckjBJuBkr3qBUYIHBQFLXYp5Nksh8U"
		fixturePriv = "super-secret-vapid-private-material-do-not-expose"
		fixtureSubj = "mailto:workbench-ops@example.com"
	)

	req := func(h http.Handler, method, target, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, method, "http://127.0.0.1"+target, strings.NewReader(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, r)
		if res.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", method, target, res.Code, want, res.Body)
		}
		if strings.Contains(res.Body.String(), fixturePriv) {
			t.Fatalf("response exposed VAPID private key: %s", res.Body)
		}
		return res
	}

	// 1. Unconfigured VAPID reports supported=true, vapidConfigured=false, no publicKey.
	unconf := NewHandler(store, nil, HandlerConfig{})
	res := req(unconf, http.MethodGet, webPushConfigPath, "", http.StatusOK)
	var cfg pushConfigResponse
	if err := json.Unmarshal(res.Body.Bytes(), &cfg); err != nil || !cfg.Supported || cfg.VAPIDConfigured || cfg.PublicKey != "" || cfg.SubscriptionCount != 0 {
		t.Fatalf("unexpected unconfigured push config: %+v (%v)", cfg, err)
	}

	// Partial VAPID config (missing private key or invalid subject) stays unconfigured.
	partial := NewHandler(store, nil, HandlerConfig{WebPushPublicKey: fixturePub, WebPushSubject: fixtureSubj})
	res = req(partial, http.MethodGet, webPushConfigPath, "", http.StatusOK)
	if err := json.Unmarshal(res.Body.Bytes(), &cfg); err != nil || cfg.VAPIDConfigured || cfg.PublicKey != "" {
		t.Fatalf("partial VAPID config should not report configured: %+v (%v)", cfg, err)
	}

	// 2. Configured VAPID returns publicKey and never exposes privateKey.
	webFS := fstest.MapFS{
		"sw.js": &fstest.MapFile{Data: []byte("self.addEventListener('push', () => {});")},
	}
	configured := NewHandler(store, webFS, HandlerConfig{
		WebPushPublicKey:  fixturePub,
		WebPushPrivateKey: fixturePriv,
		WebPushSubject:    fixtureSubj,
	})
	res = req(configured, http.MethodGet, webPushConfigPath, "", http.StatusOK)
	if err := json.Unmarshal(res.Body.Bytes(), &cfg); err != nil || !cfg.Supported || !cfg.VAPIDConfigured || cfg.PublicKey != fixturePub || cfg.SubscriptionCount != 0 {
		t.Fatalf("unexpected configured push config: %+v (%v)", cfg, err)
	}

	// Verify /sw.js serves with Service-Worker-Allowed and Cache-Control headers.
	swRes := req(configured, http.MethodGet, "/sw.js", "", http.StatusOK)
	if swRes.Header().Get("Service-Worker-Allowed") != "/" || swRes.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("unexpected /sw.js headers: %v", swRes.Header())
	}

	// 3. Subscription validation rejects non-HTTPS remote endpoints and bad keys.
	badInputs := []string{
		`{"endpoint":"http://push.example.com/sub/1","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg"}`,
		`{"endpoint":"ftp://push.example.com/sub/1","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg"}`,
		`{"endpoint":"https://push.example.com/sub/1","p256dh":"short","auth":"BTBZMqHH6r4Tts7J_aSIgg"}`,
		`{"endpoint":"https://push.example.com/sub/1","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"bad"}`,
		`{"endpoint":"https://push.example.com/sub/1","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg","keys":{"p256dh":"DIFFERENT_KEY_1234567890","auth":"BTBZMqHH6r4Tts7J_aSIgg"}}`,
	}
	for _, body := range badInputs {
		req(configured, http.MethodPost, webPushSubscriptionsPath, body, http.StatusBadRequest)
	}

	// 4. Create HTTPS subscription (201) + idempotent replay (200) + key rotation update (200).
	const sub1Body = `{"endpoint":"https://push.example.com/sub/alpha","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg"}`
	createdRes := req(configured, http.MethodPost, webPushSubscriptionsPath, sub1Body, http.StatusCreated)
	var sub1 pushSubscriptionRecord
	if err := json.Unmarshal(createdRes.Body.Bytes(), &sub1); err != nil || sub1.SubscriptionID == "" || sub1.Endpoint != "https://push.example.com/sub/alpha" {
		t.Fatalf("unexpected created subscription: %+v (%v)", sub1, err)
	}

	replayRes := req(configured, http.MethodPost, webPushSubscriptionsPath, sub1Body, http.StatusOK)
	var sub1Replay pushSubscriptionRecord
	if err := json.Unmarshal(replayRes.Body.Bytes(), &sub1Replay); err != nil || sub1Replay.SubscriptionID != sub1.SubscriptionID {
		t.Fatalf("idempotent replay changed subscription: %+v vs %+v (%v)", sub1Replay, sub1, err)
	}

	// Nested keys payload with localhost loopback endpoint is accepted.
	const sub2Body = `{"endpoint":"http://localhost:9999/push/local","keys":{"p256dh":"BNcRdreALRFXTkOOUHK1EtK2wtaz5Ry4YfYCA_0QTpQtUbVlUls0VJXg7A8u-Ts1XbjhazAkj7I99e8QcYP7DkM","auth":"tBHItJI5svbpez7KI4CCXg"}}`
	req(configured, http.MethodPost, webPushSubscriptionsPath, sub2Body, http.StatusCreated)

	res = req(configured, http.MethodGet, webPushConfigPath, "", http.StatusOK)
	if err := json.Unmarshal(res.Body.Bytes(), &cfg); err != nil || cfg.SubscriptionCount != 2 {
		t.Fatalf("expected subscriptionCount=2, got %+v (%v)", cfg, err)
	}

	// 5. Delete via JSON body and via query param; verify idempotency.
	delRes := req(configured, http.MethodDelete, webPushSubscriptionsPath, `{"endpoint":"https://push.example.com/sub/alpha"}`, http.StatusOK)
	var delBody struct {
		Removed           bool `json:"removed"`
		SubscriptionCount int  `json:"subscriptionCount"`
	}
	if err := json.Unmarshal(delRes.Body.Bytes(), &delBody); err != nil || !delBody.Removed || delBody.SubscriptionCount != 1 {
		t.Fatalf("unexpected delete response: %+v (%v)", delBody, err)
	}
	// Repeating delete returns removed=false cleanly.
	delRes2 := req(configured, http.MethodDelete, webPushSubscriptionsPath, `{"endpoint":"https://push.example.com/sub/alpha"}`, http.StatusOK)
	if err := json.Unmarshal(delRes2.Body.Bytes(), &delBody); err != nil || delBody.Removed || delBody.SubscriptionCount != 1 {
		t.Fatalf("unexpected repeated delete response: %+v (%v)", delBody, err)
	}

	// 6. Verify v68 backup and restore preserves remaining subscription.
	var archive bytes.Buffer
	if err := store.writeWorkspaceBackup(ctx, t.TempDir(), &archive); err != nil {
		t.Fatal(err)
	}
	restoredDir := filepath.Join(t.TempDir(), "v68-restored")
	if err := restoreWorkspace(ctx, bytes.NewReader(archive.Bytes()), int64(archive.Len()), restoredDir, maxRestoreDatabaseBytes); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(restoredDir)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if count, err := restored.countPushSubscriptions(ctx); err != nil || count != 1 {
		t.Fatalf("restored v68 workspace lost push subscription: count=%d err=%v", count, err)
	}

	// Delete remaining subscription via query parameter on restored store.
	restoredHandler := NewHandler(restored, nil, HandlerConfig{})
	qDelRes := req(restoredHandler, http.MethodDelete, webPushSubscriptionsPath+"?endpoint=http://localhost:9999/push/local", "", http.StatusOK)
	if err := json.Unmarshal(qDelRes.Body.Bytes(), &delBody); err != nil || !delBody.Removed || delBody.SubscriptionCount != 0 {
		t.Fatalf("unexpected query delete response: %+v (%v)", delBody, err)
	}

	// 7. Verify v67 -> v68 migration creates push_subscriptions and preserves existing data.
	v67Dir := filepath.Join(t.TempDir(), "v67")
	if err := os.MkdirAll(v67Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyDB, err := sql.Open("sqlite", filepath.Join(v67Dir, workspaceDatabase))
	if err != nil {
		t.Fatal(err)
	}
	legacyDB.SetMaxOpenConns(1)
	if err := migrate(legacyDB, 67); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyDB.ExecContext(ctx, `INSERT INTO projects (project_id, request_id, title, created_title, template_id, status, revision, created_at)
		VALUES ('p-v67', 'req-v67', 'v67课题', 'v67课题', 'freeform', 'READY', 1, '2026-01-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(v67Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	var ver int
	if err := upgraded.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&ver); err != nil || ver != workspaceSchemaVersion {
		t.Fatalf("expected upgraded schema %d, got %d (%v)", workspaceSchemaVersion, ver, err)
	}
	if _, err := upgraded.getProject(ctx, "p-v67"); err != nil {
		t.Fatalf("v67 project lost after upgrade: %v", err)
	}
	if _, created, err := upgraded.upsertPushSubscription(ctx, "https://push.example.com/upgraded", "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4", "BTBZMqHH6r4Tts7J_aSIgg"); err != nil || !created {
		t.Fatalf("upgraded v68 store failed to persist push subscription: created=%v err=%v", created, err)
	}
}
