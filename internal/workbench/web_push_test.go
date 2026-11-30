package workbench

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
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
		`{"endpoint":"http://fcm.googleapis.com/sub/1","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg"}`,
		`{"endpoint":"ftp://fcm.googleapis.com/sub/1","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg"}`,
		`{"endpoint":"https://fcm.googleapis.com/sub/1","p256dh":"short","auth":"BTBZMqHH6r4Tts7J_aSIgg"}`,
		`{"endpoint":"https://fcm.googleapis.com/sub/1","p256dh":"BAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","auth":"BTBZMqHH6r4Tts7J_aSIgg"}`,
		`{"endpoint":"https://fcm.googleapis.com/sub/1","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"AAAAAAAAAAA"}`,
		`{"endpoint":"http://localhost:9999/push/local","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg"}`,
		`{"endpoint":"https://fcm.googleapis.com/sub/1","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"bad"}`,
		`{"endpoint":"https://fcm.googleapis.com/sub/1","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg","keys":{"p256dh":"DIFFERENT_KEY_1234567890","auth":"BTBZMqHH6r4Tts7J_aSIgg"}}`,
	}
	for _, body := range badInputs {
		req(configured, http.MethodPost, webPushSubscriptionsPath, body, http.StatusBadRequest)
	}

	// 4. Create HTTPS subscription (201) + idempotent replay (200) + key rotation update (200).
	const sub1Body = `{"endpoint":"https://fcm.googleapis.com/sub/alpha","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg"}`
	createdRes := req(configured, http.MethodPost, webPushSubscriptionsPath, sub1Body, http.StatusCreated)
	var sub1 pushSubscriptionRecord
	if err := json.Unmarshal(createdRes.Body.Bytes(), &sub1); err != nil || sub1.SubscriptionID == "" || sub1.Endpoint != "https://fcm.googleapis.com/sub/alpha" {
		t.Fatalf("unexpected created subscription: %+v (%v)", sub1, err)
	}

	replayRes := req(configured, http.MethodPost, webPushSubscriptionsPath, sub1Body, http.StatusOK)
	var sub1Replay pushSubscriptionRecord
	if err := json.Unmarshal(replayRes.Body.Bytes(), &sub1Replay); err != nil || sub1Replay.SubscriptionID != sub1.SubscriptionID {
		t.Fatalf("idempotent replay changed subscription: %+v vs %+v (%v)", sub1Replay, sub1, err)
	}

	// A second browser service accepts the nested keys format produced by PushSubscription.toJSON().
	const sub2Body = `{"endpoint":"https://updates.push.services.mozilla.com/wpush/v2/beta","keys":{"p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg"}}`
	req(configured, http.MethodPost, webPushSubscriptionsPath, sub2Body, http.StatusCreated)

	res = req(configured, http.MethodGet, webPushConfigPath, "", http.StatusOK)
	if err := json.Unmarshal(res.Body.Bytes(), &cfg); err != nil || cfg.SubscriptionCount != 2 {
		t.Fatalf("expected subscriptionCount=2, got %+v (%v)", cfg, err)
	}

	// 5. Delete via JSON body and via query param; verify idempotency.
	delRes := req(configured, http.MethodDelete, webPushSubscriptionsPath, `{"endpoint":"https://fcm.googleapis.com/sub/alpha"}`, http.StatusOK)
	var delBody struct {
		Removed           bool `json:"removed"`
		SubscriptionCount int  `json:"subscriptionCount"`
	}
	if err := json.Unmarshal(delRes.Body.Bytes(), &delBody); err != nil || !delBody.Removed || delBody.SubscriptionCount != 1 {
		t.Fatalf("unexpected delete response: %+v (%v)", delBody, err)
	}
	// Repeating delete returns removed=false cleanly.
	delRes2 := req(configured, http.MethodDelete, webPushSubscriptionsPath, `{"endpoint":"https://fcm.googleapis.com/sub/alpha"}`, http.StatusOK)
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
	qDelRes := req(restoredHandler, http.MethodDelete, webPushSubscriptionsPath+"?endpoint=https://updates.push.services.mozilla.com/wpush/v2/beta", "", http.StatusOK)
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
	if _, created, err := upgraded.upsertPushSubscription(ctx, "https://fcm.googleapis.com/upgraded", "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4", "BTBZMqHH6r4Tts7J_aSIgg"); err != nil || !created {
		t.Fatalf("upgraded v68 store failed to persist push subscription: created=%v err=%v", created, err)
	}
}

func TestWebPushDeliveryEndpointSafety(t *testing.T) {
	for _, endpoint := range []string{
		"https://fcm.googleapis.com/fcm/send/test",
		"https://jmt17.google.com/fcm/send/test",
		"https://updates.push.services.mozilla.com/wpush/v2/test",
		"https://web.push.apple.com/test",
		"https://wns2-db5p.notify.windows.com/test",
	} {
		if _, ok := webPushDeliveryEndpoint(endpoint, false); !ok {
			t.Errorf("browser endpoint rejected: %s", endpoint)
		}
	}
	for _, endpoint := range []string{
		"http://127.0.0.1/push",
		"https://localhost/push",
		"https://[::1]/push",
		"https://10.0.0.1/push",
		"https://push.example.com/push",
		"http://fcm.googleapis.com/push",
		"https://fcm.googleapis.com:8443/push",
		"https://fcm.googleapis.com.example.com/push",
		"https://web.push.apple.com.example.com/push",
	} {
		if _, ok := webPushDeliveryEndpoint(endpoint, false); ok {
			t.Errorf("production unexpectedly accepted %s", endpoint)
		}
	}
	if _, ok := webPushDeliveryEndpoint("http://127.0.0.1:9876/push", true); !ok {
		t.Error("injected receiver must support loopback")
	}
	for _, address := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "100.64.0.1", "::1", "fd00::1", "::ffff:192.168.1.1"} {
		if publicWebPushAddress(netip.MustParseAddr(address)) {
			t.Errorf("production unexpectedly accepted non-public address %s", address)
		}
	}
	for _, address := range []string{"8.8.8.8", "2001:4860:4860::8888"} {
		if !publicWebPushAddress(netip.MustParseAddr(address)) {
			t.Errorf("production rejected public address %s", address)
		}
	}
}

func TestWebPushDeliveryStopsAtRedirect(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var redirectHits atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/destination", http.StatusTemporaryRedirect)
			return
		}
		redirectHits.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer gateway.Close()

	ctx := t.Context()
	project, _, err := store.createProject(ctx, createProjectInput{RequestID: "push-redirect", Title: "Push redirect", TemplateID: "freeform"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.upsertPushSubscription(ctx, gateway.URL+"/redirect", webPushExamplePublicKey, webPushExampleAuth); err != nil {
		t.Fatal(err)
	}
	if _, err := store.enqueueWebPush(ctx, project.ProjectID, "redirect-check", map[string]any{"body": "test"}); err != nil {
		t.Fatal(err)
	}
	store.configureWebPush(webPushConfig{HTTPClient: gateway.Client()})

	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		deliveries, err := store.listPushDeliveries(ctx, project.ProjectID, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(deliveries) == 1 && deliveries[0].Status != webPushDeliveryPending {
			if deliveries[0].Status != webPushDeliveryFailed || deliveries[0].HTTPStatus != http.StatusTemporaryRedirect || redirectHits.Load() != 0 {
				t.Fatalf("delivery followed redirect: %+v, destination hits=%d", deliveries[0], redirectHits.Load())
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("redirect delivery did not settle")
}

func TestWebPushProjectURL(t *testing.T) {
	for target, want := range map[string]string{
		"task":        "/?project=project%26name&task=some%2Brun",
		"workflowRun": "/?project=project%26name&workflowRun=some%2Brun",
		"scriptRun":   "/?project=project%26name&scriptRun=some%2Brun&tab=compute",
	} {
		if got := webPushProjectURL("project&name", target, "some+run"); got != want {
			t.Errorf("%s link = %q, want %q", target, got, want)
		}
	}
}

func generateTestVAPIDKeys(t *testing.T) (*ecdsa.PrivateKey, string, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubBytes := make([]byte, 65)
	pubBytes[0] = 0x04
	priv.PublicKey.X.FillBytes(pubBytes[1:33])
	priv.PublicKey.Y.FillBytes(pubBytes[33:65])
	privBytes := make([]byte, 32)
	priv.D.FillBytes(privBytes)
	return priv, base64.RawURLEncoding.EncodeToString(pubBytes), base64.RawURLEncoding.EncodeToString(privBytes)
}

func verifyVAPIDHeader(t *testing.T, authHeader, wantPub, wantAud, wantSub string, pubKey *ecdsa.PublicKey) {
	t.Helper()
	if !strings.HasPrefix(authHeader, "vapid ") {
		t.Fatalf("expected vapid Authorization header, got %q", authHeader)
	}
	parts := strings.Split(strings.TrimPrefix(authHeader, "vapid "), ",")
	var jwtToken, keyParam string
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "t=") {
			jwtToken = strings.TrimPrefix(part, "t=")
		} else if strings.HasPrefix(part, "k=") {
			keyParam = strings.TrimPrefix(part, "k=")
		}
	}
	if keyParam != wantPub {
		t.Fatalf("VAPID k= mismatch: got %q want %q", keyParam, wantPub)
	}
	segments := strings.Split(jwtToken, ".")
	if len(segments) != 3 {
		t.Fatalf("invalid VAPID JWT format: %q", jwtToken)
	}
	claimsBytes, err := base64.RawURLEncoding.DecodeString(segments[1])
	if err != nil {
		t.Fatalf("decode JWT claims: %v", err)
	}
	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(claimsBytes, &claims); err != nil {
		t.Fatalf("unmarshal JWT claims: %v", err)
	}
	if claims.Aud != wantAud || claims.Sub != wantSub || claims.Exp <= time.Now().Unix() {
		t.Fatalf("unexpected VAPID claims: %+v (want aud=%s sub=%s)", claims, wantAud, wantSub)
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(segments[2])
	if err != nil || len(sigBytes) != 64 {
		t.Fatalf("invalid ES256 signature bytes: len=%d err=%v", len(sigBytes), err)
	}
	r := new(big.Int).SetBytes(sigBytes[:32])
	s := new(big.Int).SetBytes(sigBytes[32:])
	digest := sha256.Sum256([]byte(segments[0] + "." + segments[1]))
	if !ecdsa.Verify(pubKey, digest[:], r, s) {
		t.Fatalf("VAPID ES256 signature verification failed")
	}
}

func TestWebPushServerDeliveryRetryExpiryDedupAndMigrationV70(t *testing.T) {
	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	privKey, pubB64, privB64 := generateTestVAPIDKeys(t)
	const subject = "mailto:push-test@example.com"

	var (
		mu           sync.Mutex
		okHits       int
		okAuthHeader string
		okEncoding   string
		okPayload    []byte
		retryHits    atomic.Int32
		goneHits     atomic.Int32
	)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/sub/ok":
			mu.Lock()
			okHits++
			okAuthHeader = r.Header.Get("Authorization")
			okEncoding = r.Header.Get("Content-Encoding")
			okPayload = bodyBytes
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case "/sub/retry":
			n := retryHits.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusCreated)
		case "/sub/gone":
			goneHits.Add(1)
			w.WriteHeader(http.StatusGone)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gateway.Close()

	handler := NewHandler(store, nil, HandlerConfig{
		WebPushPublicKey:  pubB64,
		WebPushPrivateKey: privB64,
		WebPushSubject:    subject,
		WebPushHTTPClient: gateway.Client(),
	})
	// Use fast backoff in tests while preserving full retry behavior.
	store.configureWebPush(webPushConfig{
		PublicKey:    pubB64,
		PrivateKey:   privB64,
		Subject:      subject,
		HTTPClient:   gateway.Client(),
		MaxAttempts:  3,
		RetryBackoff: 10 * time.Millisecond,
	})

	project, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "wp-delivery-proj",
		Title:      "Web Push 投递验证课题",
		TemplateID: "freeform",
	})
	if err != nil {
		t.Fatal(err)
	}

	const (
		sampleP256dh = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
		sampleAuth   = "BTBZMqHH6r4Tts7J_aSIgg"
	)
	subOK, _, err := store.upsertPushSubscription(ctx, gateway.URL+"/sub/ok", sampleP256dh, sampleAuth)
	if err != nil {
		t.Fatal(err)
	}
	subRetry, _, err := store.upsertPushSubscription(ctx, gateway.URL+"/sub/retry", sampleP256dh, sampleAuth)
	if err != nil {
		t.Fatal(err)
	}
	subGone, _, err := store.upsertPushSubscription(ctx, gateway.URL+"/sub/gone", sampleP256dh, sampleAuth)
	if err != nil {
		t.Fatal(err)
	}

	// (a) Trigger real task completion -> enqueues & delivers to all 3 subscriptions:
	//     /sub/ok -> 201 Created with valid VAPID JWT
	//     /sub/retry -> 503 then 201 Created on retry (attempts=2)
	//     /sub/gone -> 410 Gone, marks EXPIRED and deactivates subscription
	proposed, _, err := store.applyTaskRequest(ctx, taskRequest{
		ProjectID:   project.ProjectID,
		Action:      proposeTask,
		RequestID:   "wp-task-1",
		Instruction: "生成阶段总结",
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.applyTaskRequest(ctx, taskRequest{
		ProjectID:        project.ProjectID,
		TaskID:           proposed.TaskID,
		Action:           confirmTask,
		RequestID:        "wp-task-1-confirm",
		ExpectedRevision: proposed.Revision,
	}, true); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.claimQueuedTask(ctx, project.ProjectID, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.finishTask(ctx, project.ProjectID, claimed, taskSucceeded, "", taskResult{markdown: "# 总结完成\n"}); err != nil {
		t.Fatal(err)
	}

	// Wait for async deliveries to settle.
	deadline := time.Now().Add(5 * time.Second)
	var statusResp pushSubscriptionsStatusResponse
	for time.Now().Before(deadline) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+webPushSubscriptionsPath+"?projectId="+project.ProjectID, nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET push subscriptions returned %d: %s", rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &statusResp); err != nil {
			t.Fatal(err)
		}
		if len(statusResp.Deliveries) == 3 && statusResp.DeliveryStats.Pending == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if statusResp.DeliveryStats.Pending != 0 || statusResp.DeliveryStats.Sent != 2 || statusResp.DeliveryStats.Expired != 1 {
		t.Fatalf("unexpected delivery stats after initial task push: %+v deliveries=%+v", statusResp.DeliveryStats, statusResp.Deliveries)
	}

	// Verify (a) VAPID Authorization header & payload receipt on /sub/ok.
	mu.Lock()
	gotOKHits, gotAuth, gotEncoding, gotPayload := okHits, okAuthHeader, okEncoding, okPayload
	mu.Unlock()
	if gotOKHits != 1 {
		t.Fatalf("expected 1 hit on /sub/ok, got %d", gotOKHits)
	}
	verifyVAPIDHeader(t, gotAuth, pubB64, gateway.URL, subject, &privKey.PublicKey)
	if gotEncoding != "aes128gcm" || json.Valid(gotPayload) {
		t.Fatalf("expected encrypted push body, got encoding %q, body length %d", gotEncoding, len(gotPayload))
	}
	plaintext := decryptRFCWebPush(t, gotPayload)
	var notification struct {
		EntityID string `json:"entityId"`
		Status   string `json:"status"`
		URL      string `json:"url"`
	}
	if err := json.Unmarshal(plaintext, &notification); err != nil {
		t.Fatal(err)
	}
	wantURL := "/?project=" + project.ProjectID + "&task=" + proposed.TaskID
	if notification.EntityID != proposed.TaskID || notification.Status != taskSucceeded || notification.URL != wantURL {
		t.Fatalf("unexpected decrypted task notification: %+v", notification)
	}

	// Verify (c) retry succeeded on attempt 2.
	if retryHits.Load() != 2 {
		t.Fatalf("expected 2 attempts on /sub/retry, got %d", retryHits.Load())
	}
	bySub := make(map[string]pushDeliveryRecord)
	for _, d := range statusResp.Deliveries {
		bySub[d.SubscriptionID] = d
	}
	if bySub[subOK.SubscriptionID].Status != webPushDeliverySent || bySub[subOK.SubscriptionID].HTTPStatus != http.StatusCreated {
		t.Fatalf("unexpected /sub/ok delivery record: %+v", bySub[subOK.SubscriptionID])
	}
	if bySub[subRetry.SubscriptionID].Status != webPushDeliverySent || bySub[subRetry.SubscriptionID].Attempts != 2 || bySub[subRetry.SubscriptionID].HTTPStatus != http.StatusCreated {
		t.Fatalf("unexpected /sub/retry delivery record: %+v", bySub[subRetry.SubscriptionID])
	}
	if bySub[subGone.SubscriptionID].Status != webPushDeliveryExpired || bySub[subGone.SubscriptionID].HTTPStatus != http.StatusGone {
		t.Fatalf("unexpected /sub/gone delivery record: %+v", bySub[subGone.SubscriptionID])
	}

	// Verify (d) /sub/gone was deactivated (active=false) and countPushSubscriptions dropped to 2.
	if activeCount, err := store.countPushSubscriptions(ctx); err != nil || activeCount != 2 {
		t.Fatalf("expected 2 active subscriptions after 410 Gone, got %d (%v)", activeCount, err)
	}

	// Verify (b) deduplication: re-enqueuing the same eventKey inserts 0 rows and sends nothing.
	dupEventKey := "task:" + proposed.TaskID + ":" + taskSucceeded
	inserted, err := store.enqueueWebPush(ctx, project.ProjectID, dupEventKey, map[string]any{"kind": projectEventTaskUpdated})
	if err != nil || inserted != 0 {
		t.Fatalf("expected 0 inserted rows on duplicate eventKey, got inserted=%d err=%v", inserted, err)
	}
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	afterDupHits := okHits
	mu.Unlock()
	if afterDupHits != 1 {
		t.Fatalf("duplicate eventKey triggered extra delivery: hits=%d", afterDupHits)
	}

	// Verify (d) subsequent event does NOT send to deactivated /sub/gone.
	inserted2, err := store.enqueueWebPush(ctx, project.ProjectID, "workflow:wf-1:WAITING_CHECKPOINT:2", map[string]any{
		"kind":   projectEventWorkflowCheckpoint,
		"status": workflowWaiting,
	})
	if err != nil || inserted2 != 2 {
		t.Fatalf("expected 2 active subscriptions to receive next event (excluding deactivated 410), got inserted=%d err=%v", inserted2, err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		stats, err := store.readPushDeliveryStats(ctx)
		if err == nil && stats.Pending == 0 && stats.Sent == 4 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if goneHits.Load() != 1 {
		t.Fatalf("deactivated 410 subscription was sent to again: hits=%d", goneHits.Load())
	}

	// Verify (e) DB migration v69 -> v70 preserves projects & push_subscriptions and enables web_push_deliveries.
	v69Dir := filepath.Join(t.TempDir(), "v69")
	if err := os.MkdirAll(v69Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyDB, err := sql.Open("sqlite", filepath.Join(v69Dir, workspaceDatabase))
	if err != nil {
		t.Fatal(err)
	}
	legacyDB.SetMaxOpenConns(1)
	if err := migrate(legacyDB, 69); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(createdAtLayout)
	if _, err := legacyDB.ExecContext(ctx, `INSERT INTO projects (project_id, request_id, title, created_title, template_id, status, revision, created_at)
		VALUES ('p-v69', 'req-v69', 'v69课题', 'v69课题', 'freeform', 'READY', 1, ?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyDB.ExecContext(ctx, `INSERT INTO push_subscriptions (subscription_id, endpoint, p256dh, auth, created_at)
		VALUES ('sub-v69', 'https://fcm.googleapis.com/v69', ?, ?, ?)`, sampleP256dh, sampleAuth, now); err != nil {
		t.Fatal(err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(v69Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()

	var ver int
	if err := upgraded.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&ver); err != nil || ver != workspaceSchemaVersion {
		t.Fatalf("expected upgraded workspace schema, got %d (%v)", ver, err)
	}
	if count, err := upgraded.countPushSubscriptions(ctx); err != nil || count != 1 {
		t.Fatalf("expected existing v69 push subscription active after v70 upgrade, got count=%d err=%v", count, err)
	}
	if inserted, err := upgraded.enqueueWebPush(ctx, "p-v69", "script:run-1:SUCCEEDED", map[string]any{"status": "SUCCEEDED"}); err != nil || inserted != 1 {
		t.Fatalf("upgraded v70 store failed to enqueue web push delivery: inserted=%d err=%v", inserted, err)
	}
	// Deleting project cleans up web_push_deliveries cleanly.
	if err := upgraded.deleteProject(ctx, "p-v69", deleteProjectInput{ExpectedRevision: 1, ConfirmTitle: "v69课题"}); err != nil {
		t.Fatalf("deleteProject failed with web_push_deliveries: %v", err)
	}
	var remainingDeliveries int
	if err := upgraded.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM web_push_deliveries WHERE project_id = 'p-v69'`).Scan(&remainingDeliveries); err != nil || remainingDeliveries != 0 {
		t.Fatalf("expected web_push_deliveries cleaned on project delete, got %d (%v)", remainingDeliveries, err)
	}
}
