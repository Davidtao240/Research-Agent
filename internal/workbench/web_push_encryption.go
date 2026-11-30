package workbench

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"
)

const (
	webPushRecordSize   = 4096
	webPushHeaderSize   = 16 + 4 + 1 + 65 // salt, record size, key ID length, P-256 key
	webPushMaxPlaintext = 4096 - webPushHeaderSize - 1 - 16
)

func parseWebPushSubscriptionKeys(p256dh, auth string) (*ecdh.PublicKey, []byte, error) {
	decode := func(value string) []byte {
		if !validPushKeyToken(value, 1, 128) {
			return nil
		}
		// Accept the URL-safe form sent by browsers and the equivalent padded or standard form.
		for _, encoding := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding} {
			if decoded, err := encoding.DecodeString(strings.TrimSpace(value)); err == nil {
				return decoded
			}
		}
		return nil
	}
	publicKey, err := ecdh.P256().NewPublicKey(decode(p256dh))
	if err != nil {
		return nil, nil, errors.New("invalid push subscription P-256 public key")
	}
	authSecret := decode(auth)
	if len(authSecret) != 16 {
		return nil, nil, errors.New("push subscription authentication secret must be 16 bytes")
	}
	return publicKey, authSecret, nil
}

func encryptWebPushPayload(payload []byte, p256dh, auth string) ([]byte, error) {
	receiver, authSecret, err := parseWebPushSubscriptionKeys(p256dh, auth)
	if err != nil {
		return nil, err
	}
	sender, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	var salt [16]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return nil, err
	}
	return sealWebPushPayload(payload, receiver, authSecret, sender, salt)
}

// sealWebPushPayload implements the single final record specified by RFC 8291 §§3–4.
// https://www.rfc-editor.org/rfc/rfc8291.html#section-3
func sealWebPushPayload(payload []byte, receiver *ecdh.PublicKey, authSecret []byte, sender *ecdh.PrivateKey, salt [16]byte) ([]byte, error) {
	if len(payload) > webPushMaxPlaintext {
		return nil, errors.New("push payload exceeds 3993 bytes")
	}
	sharedSecret, err := sender.ECDH(receiver)
	if err != nil {
		return nil, err
	}
	senderKey := sender.PublicKey().Bytes()
	keyInfo := "WebPush: info\x00" + string(receiver.Bytes()) + string(senderKey)
	ikm, err := hkdf.Key(sha256.New, sharedSecret, authSecret, keyInfo, 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt[:])
	if err != nil {
		return nil, err
	}
	key, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	body := make([]byte, 0, webPushHeaderSize+len(payload)+1+gcm.Overhead())
	body = append(body, salt[:]...)
	body = binary.BigEndian.AppendUint32(body, webPushRecordSize)
	body = append(body, byte(len(senderKey)))
	body = append(body, senderKey...)
	plaintext := make([]byte, len(payload)+1)
	copy(plaintext, payload)
	plaintext[len(payload)] = 0x02 // final record delimiter
	return gcm.Seal(body, nonce, plaintext, nil), nil
}
