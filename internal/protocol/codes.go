package protocol

import (
	"crypto/rand"
	_ "embed"
	"fmt"
	"math/big"
	"strings"
)

//go:embed wordlist.txt
var wordlistRaw string

// words is the parsed wordlist, loaded once at init time.
var words []string

// wordSet is a fast lookup set for ValidateCode.
var wordSet map[string]struct{}

func init() {
	lines := strings.Split(strings.TrimSpace(wordlistRaw), "\n")
	words = make([]string, 0, len(lines))
	wordSet = make(map[string]struct{}, len(lines))
	for _, line := range lines {
		w := strings.TrimSpace(line)
		if w != "" {
			words = append(words, w)
			wordSet[w] = struct{}{}
		}
	}
}

// GenerateCode produces an n-word pairing code using crypto/rand.
// Words are joined with hyphens, e.g. "ocean-river-tiger-lamp".
func GenerateCode(n int) (string, error) {
	if n <= 0 {
		return "", fmt.Errorf("protocol.GenerateCode: n must be positive")
	}
	selected := make([]string, n)
	max := big.NewInt(int64(len(words)))
	for i := range selected {
		idx, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", fmt.Errorf("protocol.GenerateCode: %w", err)
		}
		selected[i] = words[idx.Int64()]
	}
	return strings.Join(selected, "-"), nil
}

// ValidateCode reports whether code is a properly formatted pairing code whose
// words all appear in the wordlist.
func ValidateCode(code string) bool {
	parts := strings.Split(code, "-")
	if len(parts) == 0 {
		return false
	}
	for _, p := range parts {
		if _, ok := wordSet[p]; !ok {
			return false
		}
	}
	return true
}

// ValidateNameplate reports whether s is a well-formed nameplate: a short,
// non-empty run of ASCII digits. This is all the server ever sees of a
// pairing code — the words are generated and checked only by the clients.
func ValidateNameplate(s string) bool {
	if s == "" || len(s) > 6 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// SplitCode splits a full pairing code "<nameplate>-w1-w2-w3-w4" into its
// nameplate and the remaining word portion. If code has no "-", words is "".
func SplitCode(code string) (nameplate, words string) {
	if i := strings.IndexByte(code, '-'); i >= 0 {
		return code[:i], code[i+1:]
	}
	return code, ""
}
