package obieproto

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto/internal/jcs"
)

// caseDir holds the published test cases: what a receiver does with a
// sequence of messages.
const caseDir = "../../documentation/spec/test-cases"

// testCase is the file format of a published test case.
type testCase struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Level is "must", or "should" if the case tests a recommendation.
	Level string `json:"level"`
	// Requirements are the tags of obie-0.1.md, or its sections.
	Requirements []string   `json:"requirements"`
	Steps        []caseStep `json:"steps"`
}

// caseStep is one message a receiver gets, or one question asked of it.
type caseStep struct {
	Note string `json:"note"`
	// At is the receiver's clock.
	At string `json:"at"`
	// Message is the data of a GossipSub message, byte by byte; empty for a
	// step that only asks.
	Message string `json:"message,omitempty"`
	// Accept says whether the receiver accepts the message and forwards it.
	Accept *bool `json:"accept,omitempty"`
	// GossipSub are the validation results that obie-0.1.md allows or
	// recommends, for a message that is not accepted: "ignore", "reject".
	GossipSub []string `json:"gossipsub,omitempty"`
	// InEffect are the IDs of all verdicts in effect after the step.
	InEffect []string `json:"in_effect"`
}

// caseKeys are the RFC 8032 test keys 1 and 2, as in the test vectors.
var caseKeys = []ed25519.PrivateKey{
	ed25519.NewKeyFromSeed(mustHexConst("9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60")),
	ed25519.NewKeyFromSeed(mustHexConst("4ccd089b28ff96da9db6c346ec114e0f5b8a319f35aba624da8cf6ed4fb8a6fb")),
}

// caseBuilder writes one case. Every event gets the next ID, which counts
// up, so that the greater one was made later.
type caseBuilder struct {
	t    *testing.T
	c    testCase
	next int
}

// fields are changes to an event: member path (a.b) to value; nil removes it.
type fields map[string]any

// change sets path in doc.
func change(doc map[string]any, path string, value any) {
	name, rest, nested := strings.Cut(path, ".")
	switch {
	case nested:
		change(doc[name].(map[string]any), rest, value)
	case value == nil:
		delete(doc, name)
	default:
		doc[name] = value
	}
}

// event returns the ID and the bytes of an event of publisher (0 or 1) issued
// after secs seconds, signed after changes were made.
func (b *caseBuilder) event(publisher, secs int, revoke bool, changes fields) (id, message string) {
	b.t.Helper()
	b.next++
	id = fmt.Sprintf("0199a1b2-c3d4-7000-8000-%012x", b.next)
	key := caseKeys[publisher]
	peerID, err := PeerIDFromPublicKey(key.Public().(ed25519.PublicKey))
	if err != nil {
		b.t.Fatal(err)
	}
	doc := map[string]any{
		"id": id, "spec": Spec, "type": TypeVerdict, "issued_at": caseTime(secs),
		"indicator": map[string]any{"kind": "ipv4", "value": "85.10.20.30", "scope": "/32"},
		"publisher": map[string]any{"peer_id": peerID},
	}
	if revoke {
		doc["type"], doc["reason"] = TypeRevoke, "false_positive"
	} else {
		doc["protocol"] = "ssh"
		doc["evidence"] = map[string]any{"events": 47, "reason": "password_bruteforce", "honeypot": false}
		doc["verdict"] = map[string]any{"suggested_action": "ban", "confidence": 0.9, "ttl_seconds": 3600}
	}
	for path, value := range changes {
		change(doc, path, value)
	}
	return id, b.sign(doc, key)
}

func (b *caseBuilder) sign(doc map[string]any, key ed25519.PrivateKey) string {
	b.t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		b.t.Fatal(err)
	}
	canonical, err := jcs.Transform(raw)
	if err != nil {
		b.t.Fatal(err)
	}
	change(doc, "publisher.signature", "ed25519:"+base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, canonical)))
	if raw, err = json.Marshal(doc); err != nil {
		b.t.Fatal(err)
	}
	return string(raw)
}

func (b *caseBuilder) verdict(publisher, secs int, changes fields) (id, message string) {
	b.t.Helper()
	return b.event(publisher, secs, false, changes)
}

func (b *caseBuilder) revoke(publisher, secs int, revokes string, changes fields) string {
	b.t.Helper()
	if changes == nil {
		changes = fields{}
	}
	changes["revokes"] = revokes
	_, message := b.event(publisher, secs, true, changes)
	return message
}

func (b *caseBuilder) step(at int, note, message string, accept bool, gossipsub []string, inEffect []string) {
	s := caseStep{Note: note, At: caseTime(at), Message: message, GossipSub: gossipsub, InEffect: append([]string{}, inEffect...)}
	if message != "" {
		s.Accept = &accept
	}
	b.c.Steps = append(b.c.Steps, s)
}

func (b *caseBuilder) accept(at int, note, message string, inEffect ...string) {
	b.step(at, note, message, true, nil, inEffect)
}

func (b *caseBuilder) ignore(at int, note, message string, inEffect ...string) {
	b.step(at, note, message, false, []string{"ignore"}, inEffect)
}

func (b *caseBuilder) ignoreOrReject(at int, note, message string, inEffect ...string) {
	b.step(at, note, message, false, []string{"ignore", "reject"}, inEffect)
}

func (b *caseBuilder) reject(at int, note, message string, inEffect ...string) {
	b.step(at, note, message, false, []string{"reject"}, inEffect)
}

func (b *caseBuilder) ask(at int, note string, inEffect ...string) {
	b.step(at, note, "", false, nil, inEffect)
}

// caseStart is the time of the cases. It lies far ahead, so that they also run
// on a store that drops what has expired by the computer's own clock.
var caseStart = time.Date(2126, 9, 27, 12, 0, 0, 0, time.UTC)

// caseTime is secs seconds after caseStart.
func caseTime(secs int) string {
	return caseStart.Add(time.Duration(secs) * time.Second).Format(time.RFC3339)
}

const day = 24 * 3600

var testCases = []struct {
	name, description, level string
	requirements             []string
	build                    func(b *caseBuilder)
}{
	{"01-replace", "A later verdict of the same publisher on the same address replaces the earlier one.", "must", []string{"SEM-1"},
		func(b *caseBuilder) {
			v1, m1 := b.verdict(0, 0, nil)
			v2, m2 := b.verdict(0, 60, fields{"verdict.suggested_action": "watch"})
			b.accept(1, "the first verdict", m1, v1)
			b.accept(61, "the later one replaces it", m2, v2)
			b.ask(3601, "the first would have expired, the second has not", v2)
		}},
	{"02-replace-out-of-order", "The order of arrival does not matter: an earlier verdict that arrives late is valid, but not in effect.", "must", []string{"SEM-1"},
		func(b *caseBuilder) {
			_, m1 := b.verdict(0, 0, nil)
			v2, m2 := b.verdict(0, 60, nil)
			b.accept(61, "the later verdict arrives first", m2, v2)
			b.accept(62, "the earlier one changes nothing", m1, v2)
		}},
	{"03-replace-same-second", "Of two verdicts issued in the same second, the one with the greater ID counts.", "must", []string{"SEM-1"},
		func(b *caseBuilder) {
			_, m1 := b.verdict(0, 0, nil)
			v2, m2 := b.verdict(0, 0, nil)
			b.accept(1, "the greater ID arrives first", m2, v2)
			b.accept(2, "the smaller one changes nothing", m1, v2)
		}},
	{"04-replace-shorter", "A verdict that was replaced does not come back when its short-lived successor expires.", "must",
		[]string{"SEM-1", "SEM-4"},
		func(b *caseBuilder) {
			v1, m1 := b.verdict(0, 0, nil)
			v2, m2 := b.verdict(0, 60, fields{"verdict.ttl_seconds": 60})
			b.accept(1, "an hour long", m1, v1)
			b.accept(61, "replaced by one of a minute", m2, v2)
			b.ask(120, "the second has expired")
		}},
	{"05-independent", "Verdicts of different publishers, and on a network and an address in it, do not replace each other.", "must", []string{"SEM-2"},
		func(b *caseBuilder) {
			v1, m1 := b.verdict(0, 0, nil)
			v2, m2 := b.verdict(1, 10, nil)
			v3, m3 := b.verdict(0, 20, fields{"indicator.kind": "cidr", "indicator.value": "85.10.20.0/24", "indicator.scope": "/24"})
			b.accept(1, "publisher 1 on an address", m1, v1)
			b.accept(11, "publisher 2 on the same address", m2, v1, v2)
			b.accept(21, "publisher 1 on the network around it", m3, v1, v2, v3)
		}},
	{"06-withdraw", "A withdrawal ends its verdict and does not bring back the one that was replaced. A new verdict counts again.", "must", []string{"SEM-3"},
		func(b *caseBuilder) {
			v1, m1 := b.verdict(0, 0, nil)
			v2, m2 := b.verdict(0, 60, nil)
			r2 := b.revoke(0, 120, v2, nil)
			v3, m3 := b.verdict(0, 180, nil)
			b.accept(1, "a verdict", m1, v1)
			b.accept(61, "its replacement", m2, v2)
			b.accept(121, "the replacement is withdrawn: nothing is in effect", r2)
			b.accept(181, "a new verdict", m3, v3)
		}},
	{"07-withdraw-replaced", "Withdrawing a verdict that was replaced leaves its replacement in effect.", "must", []string{"SEM-3"},
		func(b *caseBuilder) {
			v1, m1 := b.verdict(0, 0, nil)
			v2, m2 := b.verdict(0, 60, nil)
			b.accept(1, "a verdict", m1, v1)
			b.accept(61, "its replacement", m2, v2)
			b.accept(121, "the withdrawal of the first", b.revoke(0, 120, v1, nil), v2)
		}},
	{"08-withdraw-early", "A withdrawal that arrives before its verdict takes effect when the verdict arrives.", "should", []string{"SEM-3", "section 5.2"},
		func(b *caseBuilder) {
			v1, m1 := b.verdict(0, 0, nil)
			b.accept(61, "the withdrawal", b.revoke(0, 60, v1, nil))
			b.accept(62, "its verdict is accepted, but not in effect", m1)
		}},
	{"09-withdraw-foreign", "Only the publisher of a verdict can withdraw it, and only on its own address.", "must", []string{"SEM-3"},
		func(b *caseBuilder) {
			v1, m1 := b.verdict(0, 0, nil)
			b.accept(1, "a verdict of publisher 1", m1, v1)
			b.accept(61, "publisher 2 cannot withdraw it", b.revoke(1, 60, v1, nil), v1)
			b.accept(121, "nor can a withdrawal on another address", b.revoke(0, 120, v1, fields{"indicator.value": "85.10.20.31"}), v1)
		}},
	{"10-expiry", "A verdict is in effect until issued_at + ttl_seconds, and not in that second.", "must", []string{"SEM-4"},
		func(b *caseBuilder) {
			v1, m1 := b.verdict(0, 0, fields{"verdict.ttl_seconds": 600})
			b.accept(1, "ten minutes", m1, v1)
			b.ask(599, "the last second", v1)
			b.ask(600, "expired")
		}},
	{"11-clock-ahead", "An event may be dated up to 300 seconds ahead of the receiver's clock. One further ahead is dropped, and accepted when it arrives again later.", "must",
		[]string{"ENV-4"},
		func(b *caseBuilder) {
			v1, m1 := b.verdict(0, 300, nil)
			v2, m2 := b.verdict(1, 301, nil)
			b.ignore(0, "301 seconds ahead", m2)
			b.accept(0, "300 seconds ahead", m1, v1)
			b.accept(1, "the dropped one, a second later", m2, v1, v2)
		}},
	{"12-expired-on-arrival", "An event that has expired when it arrives is dropped. If it expired up to 300 seconds ago, the forwarding peer is not blamed.", "must",
		[]string{"RCV-2", "section 9"},
		func(b *caseBuilder) {
			_, m1 := b.verdict(0, 0, fields{"verdict.ttl_seconds": 600})
			_, m2 := b.verdict(0, 1, fields{"verdict.ttl_seconds": 600})
			v3, _ := b.verdict(0, 2, nil)
			r := b.revoke(0, 3, v3, nil)
			b.ignore(600, "in the second it expires", m1)
			b.ignoreOrReject(902, "expired 301 seconds ago", m2)
			b.ignoreOrReject(3+30*day+301, "a withdrawal lives 30 days", r)
		}},
	{"13-dropped", "Events that break a rule are rejected. Each breaks one rule only; the signature is right unless the note says otherwise.", "must",
		[]string{"RCV-1", "RCV-3", "ENC-1", "ENC-2", "ENC-3", "ENV-1", "ENV-2", "ENV-3", "IND-2", "IND-5", "SIG-3", "ID-2", "TRN-2", "VER-1", "VER-2"},
		func(b *caseBuilder) {
			bad := func(note string, changes fields) {
				b.t.Helper()
				_, m := b.verdict(0, 0, changes)
				b.reject(1, note, m)
			}
			bad("another protocol version", fields{"spec": "obie/0.2"})
			bad("an unknown type", fields{"type": "indicator.observed"})
			bad("an unknown member", fields{"note": "x"})
			bad("an unknown nested member", fields{"evidence.sensor": "x"})
			bad("a required member is missing", fields{"evidence.honeypot": nil})
			bad("a member of the other type", fields{"reason": "false_positive"})
			bad("a number as a string", fields{"verdict.ttl_seconds": "3600"})
			bad("a lifetime below 60 seconds", fields{"verdict.ttl_seconds": 59})
			bad("a lifetime above 30 days", fields{"verdict.ttl_seconds": 30*day + 1})
			bad("a confidence above 1", fields{"verdict.confidence": 1.01})
			bad("a service name in capitals", fields{"protocol": "SSH"})
			bad("a reason with a hyphen", fields{"evidence.reason": "port-scan"})
			bad("an address that is not canonical", fields{"indicator.kind": "ipv6", "indicator.value": "2a01:04f8:c17:b8f::2", "indicator.scope": "/128"})
			bad("a network with host bits set", fields{"indicator.kind": "cidr", "indicator.value": "85.10.20.30/24", "indicator.scope": "/24"})
			bad("a private address", fields{"indicator.value": "192.168.1.10"})
			bad("a time zone other than Z", fields{"issued_at": "2126-09-27T14:00:00+02:00"})
			own := fmt.Sprintf("0199a1b2-c3d4-7000-8000-%012x", b.next+1)
			b.reject(1, "a withdrawal of itself", b.revoke(0, 0, own, nil))

			_, m := b.verdict(0, 0, nil)
			b.reject(1, "changed after it was signed", strings.Replace(m, `"events":47`, `"events":48`, 1))
			_, m = b.verdict(0, 0, nil)
			b.reject(1, "signed by another key than the one it names", strings.Replace(m, b.peerID(0), b.peerID(1), 1))
			_, m = b.verdict(0, 0, nil)
			b.reject(1, "the same member twice", strings.Replace(m, `"protocol":"ssh"`, `"protocol":"ssh","protocol":"ssh"`, 1))
			_, m = b.verdict(0, 0, nil)
			b.reject(1, "longer than 4096 bytes, because of blanks", strings.Replace(m, "{", "{"+strings.Repeat(" ", 4097-len(m)), 1))
			_, m = b.verdict(0, 0, nil)
			b.reject(1, "two events in one message", m+m)
			_, m = b.verdict(0, 0, nil)
			b.reject(1, "an event in a list", "["+m+"]")
			b.reject(1, "no JSON", "not an event")
		}},
	{"14-duplicate", "An event that arrives again is not forwarded again and changes nothing, also after it was withdrawn.", "should", []string{"section 10"},
		func(b *caseBuilder) {
			v1, m1 := b.verdict(0, 0, nil)
			b.accept(1, "a verdict", m1, v1)
			b.ignore(2, "the same again", m1, v1)
			b.accept(61, "its withdrawal", b.revoke(0, 60, v1, nil))
			b.ignore(62, "the same once more", m1)
		}},
	{"15-names", "Names of services and reasons that a receiver does not know are accepted, and so is the value for no single service.", "must", []string{"NAM-1"},
		func(b *caseBuilder) {
			v1, m1 := b.verdict(0, 0, fields{"protocol": "any", "evidence.reason": "port_scan"})
			v2, m2 := b.verdict(1, 0, fields{"protocol": "made-up_service", "evidence.reason": "made_up_reason"})
			b.accept(1, "no single service", m1, v1)
			b.accept(2, "names that no list has", m2, v1, v2)
			b.accept(61, "a withdrawal with an unknown reason", b.revoke(1, 60, v2, fields{"reason": "made_up_reason"}), v1)
		}},
}

func (b *caseBuilder) peerID(publisher int) string {
	b.t.Helper()
	id, err := PeerIDFromPublicKey(caseKeys[publisher].Public().(ed25519.PublicKey))
	if err != nil {
		b.t.Fatal(err)
	}
	return id
}

// TestCaseFiles regenerates the published test cases and compares them with
// the files in documentation/spec/test-cases. internal/gossip runs them
// against the node (TestPublishedCases).
func TestCaseFiles(t *testing.T) {
	want := map[string]bool{}
	for _, tc := range testCases {
		b := &caseBuilder{t: t, c: testCase{Name: tc.name, Description: tc.description, Level: tc.level, Requirements: tc.requirements}}
		tc.build(b)
		data, err := marshalVector(b.c)
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(caseDir, tc.name+".json")
		want[filepath.Base(file)] = true
		if *updateVectors {
			if err := os.WriteFile(file, data, 0o644); err != nil { // #nosec G306 -- documentation, world-readable by design
				t.Fatal(err)
			}
			continue
		}
		if onDisk, err := os.ReadFile(file); err != nil || !bytes.Equal(onDisk, data) { // #nosec G304 -- fixed path below the repository
			t.Errorf("%s is out of date (%v); run `go generate ./pkg/obieproto` if the change is intended", file, err)
		}
	}
	files, err := filepath.Glob(filepath.Join(caseDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !want[filepath.Base(f)] {
			t.Errorf("%s is not generated by TestCaseFiles; remove it", f)
		}
	}
}
