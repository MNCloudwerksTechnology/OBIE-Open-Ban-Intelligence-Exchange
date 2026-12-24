package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mr-tron/base58"
)

// testAddress is what every test verdict names: public by the rules of
// obie/0.1, but in a part of 2000::/3 that belongs to nobody, so that a test
// verdict can block nobody.
const testAddress = "2000:b1e::1"

// peerIDOf returns the libp2p peer ID of a key.
func peerIDOf(key ed25519.PrivateKey) string {
	return base58.Encode(append([]byte{0x00, 0x24, 0x08, 0x01, 0x12, 0x20}, key.Public().(ed25519.PublicKey)...))
}

func newEventID(now time.Time) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	ms := now.UnixMilli()
	for i := range 6 {
		b[i] = byte(ms >> (8 * (5 - i))) // #nosec G115 -- one byte of the time.
	}
	b[6], b[8] = b[6]&0x0f|0x70, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// document returns an unsigned event without its type's members.
func document(key ed25519.PrivateKey, kind string, issued time.Time) map[string]any {
	return map[string]any{
		"id": newEventID(issued), "spec": "obie/0.1", "type": kind, "issued_at": issued.UTC().Format("2006-01-02T15:04:05Z"),
		"indicator": map[string]any{"kind": "ipv6", "value": testAddress, "scope": "/128"},
		"publisher": map[string]any{"peer_id": peerIDOf(key)},
	}
}

// verdict returns a verdict that asks for nothing: watch, with the least
// confidence, for a few minutes. change may break it before it is signed.
func verdict(key ed25519.PrivateKey, issued time.Time, change func(map[string]any)) (id, event string) {
	doc := document(key, "indicator.verdict", issued)
	doc["protocol"] = "any"
	doc["evidence"] = map[string]any{"events": 1, "reason": "interop_check", "honeypot": false}
	doc["verdict"] = map[string]any{"suggested_action": "watch", "confidence": 0.01, "ttl_seconds": 600}
	if change != nil {
		change(doc)
	}
	return doc["id"].(string), sign(key, doc)
}

func revocation(key ed25519.PrivateKey, revokes string) (id, event string) {
	doc := document(key, "indicator.revoke", time.Now())
	doc["revokes"], doc["reason"] = revokes, "interop_check"
	return doc["id"].(string), sign(key, doc)
}

// sign signs doc. With sorted names, ASCII text and numbers this short,
// encoding/json writes the canonical form of RFC 8785.
func sign(key ed25519.PrivateKey, doc map[string]any) string {
	canonical, err := json.Marshal(doc)
	if err != nil {
		panic(err) // Only maps, text and numbers.
	}
	doc["publisher"].(map[string]any)["signature"] = "ed25519:" + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, canonical))
	signed, err := json.Marshal(doc)
	if err != nil {
		panic(err)
	}
	// A blank after each comma of the outer object shows whether the bytes
	// are passed on or written anew.
	return strings.Replace(string(signed), `,"publisher"`, ` , "publisher"`, 1)
}
