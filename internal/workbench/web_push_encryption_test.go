package workbench

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"testing"
)

// Public example inputs from RFC 8291, section 5 and appendix A.
const (
	webPushExampleReceiverKey = "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"
	webPushExamplePublicKey   = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	webPushExampleAuth        = "BTBZMqHH6r4Tts7J_aSIgg"
)

func decodeWebPushExample(t *testing.T, value string) []byte {
	t.Helper()
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		t.Fatal(err)
	}
	return decoded
}

func TestWebPushEncryptionRFC8291(t *testing.T) {
	const plaintext = "When I grow up, I want to be a watermelon"
	want := decodeWebPushExample(t, "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml"+
		"mlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPT"+
		"pK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN")
	receiver, auth, err := parseWebPushSubscriptionKeys(webPushExamplePublicKey, webPushExampleAuth)
	if err != nil {
		t.Fatal(err)
	}
	sender, err := ecdh.P256().NewPrivateKey(decodeWebPushExample(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	salt := [16]byte(decodeWebPushExample(t, "DGv6ra1nlYgDCS1FRnbzlw"))
	got, err := sealWebPushPayload([]byte(plaintext), receiver, auth, sender, salt)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("RFC 8291 body mismatch: got %x want %x (error: %v)", got, want, err)
	}
	if got := string(decryptRFCWebPush(t, want)); got != plaintext {
		t.Fatalf("receiver plaintext = %q", got)
	}
}

func TestWebPushEncryptionPayloadLimit(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 3993)
	body, err := encryptWebPushPayload(payload, webPushExamplePublicKey, webPushExampleAuth)
	if err != nil || len(body) != 4096 || !bytes.Equal(decryptRFCWebPush(t, body), payload) {
		t.Fatalf("maximum-size delivery: body length %d, error %v", len(body), err)
	}
	if _, err := encryptWebPushPayload(append(payload, 'x'), webPushExamplePublicKey, webPushExampleAuth); err == nil {
		t.Fatal("oversized payload must be rejected")
	}
}

func decryptRFCWebPush(t *testing.T, body []byte) []byte {
	t.Helper()
	if len(body) < 103 || len(body) > 4096 || body[20] != 65 || int(binary.BigEndian.Uint32(body[16:20])) <= len(body[86:]) {
		t.Fatalf("invalid single-record Web Push body of %d bytes", len(body))
	}
	curve := ecdh.P256()
	receiver, err := curve.NewPrivateKey(decodeWebPushExample(t, webPushExampleReceiverKey))
	if err != nil {
		t.Fatal(err)
	}
	sender, err := curve.NewPublicKey(body[21:86])
	if err != nil {
		t.Fatal(err)
	}
	shared, err := receiver.ECDH(sender)
	if err != nil {
		t.Fatal(err)
	}
	// Expand the single SHA-256 block directly to check delivery independently of the sender's HKDF calls.
	hmac256 := func(key, input []byte) []byte {
		m := hmac.New(sha256.New, key)
		m.Write(input)
		return m.Sum(nil)
	}
	keyInfo := "WebPush: info\x00" + string(receiver.PublicKey().Bytes()) + string(sender.Bytes()) + "\x01"
	ikm := hmac256(hmac256(decodeWebPushExample(t, webPushExampleAuth), shared), []byte(keyInfo))
	prk := hmac256(body[:16], ikm)
	block, err := aes.NewCipher(hmac256(prk, []byte("Content-Encoding: aes128gcm\x00\x01"))[:16])
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := hmac256(prk, []byte("Content-Encoding: nonce\x00\x01"))[:12]
	message, err := gcm.Open(nil, nonce, body[86:], nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(message) == 0 || message[len(message)-1] != 2 {
		t.Fatal("missing final record delimiter")
	}
	return message[:len(message)-1]
}
