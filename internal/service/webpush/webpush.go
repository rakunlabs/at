// Package webpush sends Web Push messages: payload encryption per RFC 8291
// (aes128gcm, RFC 8188) and VAPID authentication per RFC 8292. Standard
// library only.
package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// MaxPayload is the largest plaintext that fits one record of a 4096-byte
// push message (RFC 8291 §4: 4096 - 86 bytes of header, tag and delimiter).
const MaxPayload = 3993

// recordSize is the RFC 8188 record size advertised in the header.
const recordSize = 4096

var b64 = base64.RawURLEncoding

// Keys is a VAPID key pair, both as unpadded base64url: the raw 32-byte
// private scalar and the 65-byte uncompressed public point.
type Keys struct {
	Private string
	Public  string
}

// GenerateKeys creates a new VAPID key pair.
func GenerateKeys() (Keys, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Keys{}, fmt.Errorf("generate vapid key: %w", err)
	}
	priv, err := key.Bytes()
	if err != nil {
		return Keys{}, err
	}
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		return Keys{}, err
	}
	return Keys{Private: b64.EncodeToString(priv), Public: b64.EncodeToString(pub)}, nil
}

func (k Keys) signer() (*ecdsa.PrivateKey, error) {
	raw, err := b64.DecodeString(k.Private)
	if err != nil {
		return nil, fmt.Errorf("decode vapid private key: %w", err)
	}
	return ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
}

// Subscription is what PushManager.subscribe returns in the browser.
type Subscription struct {
	Endpoint string `json:"endpoint"`
	P256dh   string `json:"p256dh"`
	Auth     string `json:"auth"`
}

// decodeKey accepts base64url with or without padding (browsers differ).
func decodeKey(v string) ([]byte, error) {
	v = strings.TrimRight(strings.NewReplacer("+", "-", "/", "_").Replace(strings.TrimSpace(v)), "=")
	return b64.DecodeString(v)
}

// Validate checks the shape of a subscription. The endpoint must be an https
// URL without credentials; the keys must be a P-256 point and a 16-byte
// secret.
func (s Subscription) Validate() error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(s.Endpoint) > 2048 {
		return errors.New("push endpoint must be an https URL")
	}
	pub, err := decodeKey(s.P256dh)
	if err != nil {
		return errors.New("invalid p256dh key")
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil {
		return errors.New("invalid p256dh key")
	}
	auth, err := decodeKey(s.Auth)
	if err != nil || len(auth) != 16 {
		return errors.New("invalid auth secret")
	}
	return nil
}

// Encrypt encrypts a payload for one subscription (RFC 8291). The result is
// the request body sent with Content-Encoding: aes128gcm.
func Encrypt(payload []byte, sub Subscription) ([]byte, error) {
	if len(payload) > MaxPayload {
		return nil, fmt.Errorf("push payload exceeds %d bytes", MaxPayload)
	}
	uaRaw, err := decodeKey(sub.P256dh)
	if err != nil {
		return nil, fmt.Errorf("decode p256dh: %w", err)
	}
	uaPublic, err := ecdh.P256().NewPublicKey(uaRaw)
	if err != nil {
		return nil, fmt.Errorf("parse p256dh: %w", err)
	}
	authSecret, err := decodeKey(sub.Auth)
	if err != nil || len(authSecret) != 16 {
		return nil, errors.New("invalid auth secret")
	}
	asPrivate, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encryptWith(payload, uaPublic, authSecret, asPrivate, salt)
}

func encryptWith(payload []byte, uaPublic *ecdh.PublicKey, authSecret []byte, asPrivate *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	asPublic := asPrivate.PublicKey().Bytes()
	shared, err := asPrivate.ECDH(uaPublic)
	if err != nil {
		return nil, err
	}
	cek, nonce, err := contentKeys(shared, authSecret, uaPublic.Bytes(), asPublic, salt)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// One record: the payload followed by the last-record delimiter.
	plain := append(append(make([]byte, 0, len(payload)+1), payload...), 0x02)
	sealed := gcm.Seal(nil, nonce, plain, nil)

	var out bytes.Buffer
	out.Write(salt)
	_ = binary.Write(&out, binary.BigEndian, uint32(recordSize))
	out.WriteByte(byte(len(asPublic)))
	out.Write(asPublic)
	out.Write(sealed)
	return out.Bytes(), nil
}

// contentKeys derives the content encryption key and nonce (RFC 8291 §3.4).
func contentKeys(shared, authSecret, uaPublic, asPublic, salt []byte) ([]byte, []byte, error) {
	info := append(append([]byte("WebPush: info\x00"), uaPublic...), asPublic...)
	ikm, err := hkdf.Key(sha256.New, shared, authSecret, string(info), 32)
	if err != nil {
		return nil, nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, nil, err
	}
	return cek, nonce, nil
}

// vapidToken signs the ES256 JWT for the endpoint's origin (RFC 8292 §2).
func vapidToken(keys Keys, endpoint, subject string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	signer, err := keys.signer()
	if err != nil {
		return "", err
	}
	header := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, err := json.Marshal(map[string]any{
		"aud": u.Scheme + "://" + u.Host,
		"exp": now.Add(12 * time.Hour).Unix(),
		"sub": subject,
	})
	if err != nil {
		return "", err
	}
	unsigned := header + "." + b64.EncodeToString(claims)
	digest := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, signer, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return unsigned + "." + b64.EncodeToString(sig), nil
}

// verifyES256 checks a JWT signature; used by tests.
func verifyES256(pub *ecdsa.PublicKey, token string) bool {
	i := strings.LastIndex(token, ".")
	if i < 0 {
		return false
	}
	sig, err := b64.DecodeString(token[i+1:])
	if err != nil || len(sig) != 64 {
		return false
	}
	digest := sha256.Sum256([]byte(token[:i]))
	return ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}

// Options of one push message.
type Options struct {
	// Subject identifies the sender to the push service: a mailto: or https URL.
	Subject string
	// TTL is how long the push service may hold the message.
	TTL time.Duration
	// Urgency is very-low | low | normal | high.
	Urgency string
	// Topic replaces an undelivered message with the same topic.
	Topic string
}

// Result of a delivery attempt.
type Result struct {
	Status int
	// Gone means the subscription no longer exists (404/410) and should be
	// removed.
	Gone bool
}

// Send encrypts and posts one message.
func Send(ctx context.Context, client *http.Client, keys Keys, sub Subscription, payload []byte, opts Options) (Result, error) {
	if err := sub.Validate(); err != nil {
		return Result{}, err
	}
	body, err := Encrypt(payload, sub)
	if err != nil {
		return Result{}, err
	}
	token, err := vapidToken(keys, sub.Endpoint, opts.Subject, time.Now())
	if err != nil {
		return Result{}, fmt.Errorf("sign vapid token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", strconv.Itoa(int(ttl.Seconds())))
	if opts.Urgency != "" {
		req.Header.Set("Urgency", opts.Urgency)
	}
	if opts.Topic != "" {
		req.Header.Set("Topic", opts.Topic)
	}
	req.Header.Set("Authorization", "vapid t="+token+", k="+keys.Public)
	resp, err := client.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("push request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	res := Result{Status: resp.StatusCode, Gone: resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone}
	if resp.StatusCode/100 != 2 {
		return res, fmt.Errorf("push service answered %d", resp.StatusCode)
	}
	return res, nil
}
