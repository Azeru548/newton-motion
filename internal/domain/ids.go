// Package domain holds Newton's core value types and invariants. It is pure:
// it imports the standard library and nothing else (NEWTON_ARCHITECTURE.md
// §2.2). Persistence rows, wire formats and rendering decisions live elsewhere.
package domain

import (
	"crypto/rand"
	"fmt"
	"strings"
	"time"
)

// ProjectID is a project's stable identity: the prefix "prj_" followed by a
// canonical (uppercase) ULID. ULIDs sort by creation time, which keeps ids
// useful as cursors.
type ProjectID string

// ReferenceID is a reference's stable identity: the prefix "ref_" followed by
// a canonical ULID. Segments and artifacts hang off it, so it must be minted
// once and never reused.
type ReferenceID string

// AgentRunID identifies one terminal-agent execution record.
type AgentRunID string

const (
	// ProjectIDPrefix prefixes every project id.
	ProjectIDPrefix = "prj_"
	// ReferenceIDPrefix prefixes every reference id.
	ReferenceIDPrefix = "ref_"
	// AgentRunIDPrefix prefixes every terminal-agent execution record.
	AgentRunIDPrefix = "agr_"

	ulidLength   = 26
	ulidAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	// ulidMaxFirst is the largest legal first character: 26 characters carry
	// 130 bits, and the ULID value is only 128 bits, so the first two bits of
	// the first character must be zero ("7" is the largest).
	ulidMaxFirst = 7
)

// ulidValue maps each byte to its Crockford value, or -1 when not in the
// alphabet. Deliberately strict: no lowercase, no I, L, O or U.
var ulidValue = func() [256]int8 {
	var table [256]int8
	for i := range table {
		table[i] = -1
	}
	for i := 0; i < len(ulidAlphabet); i++ {
		table[ulidAlphabet[i]] = int8(i)
	}
	return table
}()

// NewProjectID returns a fresh project id: a 48-bit millisecond timestamp
// followed by 80 random bits, rendered as a canonical ULID (architecture
// §16.1 notes the ULID dependency can be replaced by ~30 lines of crypto/rand;
// the stdlib-only rule for `domain` requires it).
func NewProjectID() ProjectID { return ProjectID(newULIDID(ProjectIDPrefix)) }

// NewReferenceID returns a fresh reference id with the same shape as a project
// id and its own prefix.
func NewReferenceID() ReferenceID { return ReferenceID(newULIDID(ReferenceIDPrefix)) }

// NewAgentRunID returns a fresh terminal-agent execution id.
func NewAgentRunID() AgentRunID { return AgentRunID(newULIDID(AgentRunIDPrefix)) }

// ParseAgentRunID validates s as a canonical agent execution id.
func ParseAgentRunID(s string) (AgentRunID, error) {
	if err := parseULIDID(s, AgentRunIDPrefix, "agent run"); err != nil {
		return "", err
	}
	return AgentRunID(s), nil
}

// newULIDID mints prefix + a canonical ULID.
func newULIDID(prefix string) string {
	var b [16]byte
	ms := uint64(time.Now().UnixMilli())
	for i := 0; i < 6; i++ {
		b[i] = byte(ms >> uint(40-8*i))
	}
	if _, err := rand.Read(b[6:]); err != nil {
		// The signature has no error return by plan §4; an unusable CSPRNG is
		// a process fault, not a recoverable input error.
		panic("domain: random source failed: " + err.Error())
	}
	return prefix + encodeULID(b)
}

// ParseProjectID validates s and returns it as a ProjectID. It accepts only
// canonical ids: the "prj_" prefix, a 26-character uppercase Crockford ULID,
// and no zero ULID. Formatting a parsed id reproduces s exactly.
func ParseProjectID(s string) (ProjectID, error) {
	if err := parseULIDID(s, ProjectIDPrefix, "project"); err != nil {
		return "", err
	}
	return ProjectID(s), nil
}

// ParseReferenceID validates s and returns it as a ReferenceID, with the same
// strictness as ParseProjectID.
func ParseReferenceID(s string) (ReferenceID, error) {
	if err := parseULIDID(s, ReferenceIDPrefix, "reference"); err != nil {
		return "", err
	}
	return ReferenceID(s), nil
}

// parseULIDID checks prefix, length, case and the encoded value.
func parseULIDID(s, prefix, what string) error {
	if !strings.HasPrefix(s, prefix) {
		return E(CodeValidation, "invalid %s id %q", what, s).
			WithDetail("%s ids start with %q", what, prefix)
	}
	enc := s[len(prefix):]
	if len(enc) != ulidLength {
		return E(CodeValidation, "invalid %s id %q", what, s).
			WithDetail("expected %d characters after the prefix, got %d", ulidLength, len(enc))
	}
	if enc != strings.ToUpper(enc) {
		return E(CodeValidation, "invalid %s id %q", what, s).
			WithDetail("the ULID part must be uppercase")
	}
	b, err := decodeULID(enc)
	if err != nil {
		return E(CodeValidation, "invalid %s id %q", what, s).
			WithDetail("%v", err)
	}
	if isZeroULID(b) {
		return E(CodeValidation, "invalid %s id %q", what, s).
			WithDetail("the zero ULID is not a %s id", what)
	}
	return nil
}

// String returns the canonical textual form.
func (r ReferenceID) String() string { return string(r) }

// IsZero reports whether the id is unset.
func (r ReferenceID) IsZero() bool { return r == "" }

// String returns the canonical textual form.
func (p ProjectID) String() string { return string(p) }

// String returns the canonical textual form.
func (r AgentRunID) String() string { return string(r) }

// IsZero reports whether the id is unset.
func (r AgentRunID) IsZero() bool { return r == "" }

// IsZero reports whether the id is unset.
func (p ProjectID) IsZero() bool { return p == "" }

// encodeULID renders 16 bytes as 26 Crockford base32 characters. The 128-bit
// value is left-padded with two zero bits to fill the first character.
func encodeULID(b [16]byte) string {
	var out [ulidLength]byte
	for i := 0; i < ulidLength; i++ {
		var v byte
		for j := 0; j < 5; j++ {
			v <<= 1
			pos := i*5 + j - 2 // -2 accounts for the leading zero bits
			if pos >= 0 && b[pos/8]&(1<<uint(7-pos%8)) != 0 {
				v |= 1
			}
		}
		out[i] = ulidAlphabet[v]
	}
	return string(out[:])
}

// decodeULID parses 26 canonical Crockford characters back into 16 bytes.
func decodeULID(s string) ([16]byte, error) {
	var b [16]byte
	for i := 0; i < len(s); i++ {
		v := ulidValue[s[i]]
		if v < 0 {
			return b, fmt.Errorf("invalid Crockford character %q at position %d", s[i], i)
		}
		if i == 0 && int(v) > ulidMaxFirst {
			return b, fmt.Errorf("value overflows 128 bits")
		}
		for j := 0; j < 5; j++ {
			bit := (uint8(v) >> uint(4-j)) & 1
			pos := i*5 + j - 2
			if pos < 0 {
				continue // leading zero bits, already bounded by ulidMaxFirst
			}
			b[pos/8] |= bit << uint(7-pos%8)
		}
	}
	return b, nil
}

func isZeroULID(b [16]byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}
