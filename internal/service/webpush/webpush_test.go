package webpush

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func mustDecode(t *testing.T, v string) []byte {
	t.Helper()
	b, err := decodeKey(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestRFC8291Vector reproduces RFC 8291 Appendix A byte for byte.
func TestRFC8291Vector(t *testing.T) {
	asPriv, err := ecdh.P256().NewPrivateKey(mustDecode(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	uaPub, err := ecdh.P256().NewPublicKey(mustDecode(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := encryptWith([]byte("When I grow up, I want to be a watermelon"), uaPub,
		mustDecode(t, "BTBZMqHH6r4Tts7J_aSIgg"), asPriv, mustDecode(t, "DGv6ra1nlYgDCS1FRnbzlw"))
	if err != nil {
		t.Fatal(err)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if b64.EncodeToString(got) != want {
		t.Fatalf("ciphertext\n got %s\nwant %s", b64.EncodeToString(got), want)
	}
}

// decrypt is the user agent's side of RFC 8291.
func decrypt(t *testing.T, body []byte, ua *ecdh.PrivateKey, auth []byte) []byte {
	t.Helper()
	salt, rs, idLen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if rs != recordSize {
		t.Fatalf("record size %d", rs)
	}
	asRaw := body[21 : 21+idLen]
	asPub, err := ecdh.P256().NewPublicKey(asRaw)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := ua.ECDH(asPub)
	if err != nil {
		t.Fatal(err)
	}
	cek, nonce, err := contentKeys(shared, auth, ua.PublicKey().Bytes(), asRaw, salt)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[21+idLen:], nil)
	if err != nil {
		t.Fatal(err)
	}
	if plain[len(plain)-1] != 0x02 {
		t.Fatal("missing last-record delimiter")
	}
	return plain[:len(plain)-1]
}

func TestSendEndToEnd(t *testing.T) {
	keys, err := GenerateKeys()
	if err != nil {
		t.Fatal(err)
	}
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	var gotBody []byte
	var gotHeader http.Header
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotHeader = r.Header.Clone()
		if strings.HasSuffix(r.URL.Path, "/gone") {
			w.WriteHeader(http.StatusGone)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	sub := Subscription{Endpoint: srv.URL + "/push/abc", P256dh: b64.EncodeToString(ua.PublicKey().Bytes()), Auth: b64.EncodeToString(auth)}
	payload, _ := json.Marshal(map[string]string{"title": "hi"})
	res, err := Send(t.Context(), srv.Client(), keys, sub, payload, Options{Subject: "mailto:ops@example.com", Urgency: "high", Topic: "t1", TTL: time.Hour})
	if err != nil || res.Status != http.StatusCreated {
		t.Fatalf("send: %+v %v", res, err)
	}
	if !bytes.Equal(decrypt(t, gotBody, ua, auth), payload) {
		t.Fatal("payload did not round-trip")
	}
	if gotHeader.Get("Content-Encoding") != "aes128gcm" || gotHeader.Get("TTL") != "3600" || gotHeader.Get("Urgency") != "high" || gotHeader.Get("Topic") != "t1" {
		t.Fatalf("headers: %v", gotHeader)
	}
	authz := gotHeader.Get("Authorization")
	if !strings.HasPrefix(authz, "vapid t=") || !strings.HasSuffix(authz, ", k="+keys.Public) {
		t.Fatalf("authorization: %s", authz)
	}
	token := strings.TrimSuffix(strings.TrimPrefix(authz, "vapid t="), ", k="+keys.Public)
	pubRaw := mustDecode(t, keys.Public)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pubRaw)
	if err != nil {
		t.Fatal(err)
	}
	if !verifyES256(pub, token) {
		t.Fatal("vapid signature does not verify")
	}
	parts := strings.Split(token, ".")
	claims, _ := b64.DecodeString(parts[1])
	var c map[string]any
	_ = json.Unmarshal(claims, &c)
	if c["aud"] != srv.URL || c["sub"] != "mailto:ops@example.com" {
		t.Fatalf("claims: %v", c)
	}

	sub.Endpoint = srv.URL + "/push/gone"
	if res, err := Send(t.Context(), srv.Client(), keys, sub, payload, Options{}); err == nil || !res.Gone {
		t.Fatalf("gone: %+v %v", res, err)
	}
}

func TestSubscriptionValidate(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	good := Subscription{Endpoint: "https://push.example.com/x", P256dh: b64.EncodeToString(ua.PublicKey().Bytes()), Auth: b64.EncodeToString(make([]byte, 16))}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	// Browsers sometimes hand out padded standard base64.
	padded := good
	padded.Auth = "AAAAAAAAAAAAAAAAAAAAAA=="
	if err := padded.Validate(); err != nil {
		t.Fatalf("padded: %v", err)
	}
	for name, s := range map[string]Subscription{
		"http":        {Endpoint: "http://push.example.com/x", P256dh: good.P256dh, Auth: good.Auth},
		"credentials": {Endpoint: "https://u:p@push.example.com/x", P256dh: good.P256dh, Auth: good.Auth},
		"bad key":     {Endpoint: good.Endpoint, P256dh: "AAAA", Auth: good.Auth},
		"short auth":  {Endpoint: good.Endpoint, P256dh: good.P256dh, Auth: "AAAA"},
	} {
		if s.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := Encrypt(make([]byte, MaxPayload+1), good); err == nil {
		t.Fatal("oversized payload accepted")
	}
}
