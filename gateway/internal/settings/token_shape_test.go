package settings

import (
	"regexp"
	"testing"
)

func TestCardTokenShape(t *testing.T) {
	// Letters and digits only: the underscore in base64url sat one character after the
	// prefix and read as a second separator.
	shape := regexp.MustCompile(`^me_[A-Za-z0-9]{24}$`)
	seen := map[string]bool{}
	for i := 0; i < 500; i++ {
		token := NewCardToken()
		if !shape.MatchString(token) {
			t.Fatalf("token %q is not me_ plus 24 letters and digits", token)
		}
		if seen[token] {
			t.Fatalf("token %q was minted twice", token)
		}
		seen[token] = true
	}
}
