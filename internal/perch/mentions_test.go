package perch_test

import (
	"testing"

	"github.com/LouisParkin/Perch/internal/perch"
)

func TestDefuseMentions(t *testing.T) {
	for _, tt := range []struct{ name, in, want string }{
		{"login", "@someone, thanks.", "`@someone`, thanks."},
		{"org and name", "Bump @types/node.", "Bump `@types/node`."},
		{"email", "Mail dev@example.com.", "Mail dev@example.com."},
		{"code span", "See `@inside-code` and ``a ` @b``.", "See `@inside-code` and ``a ` @b``."},
		{"code span across lines", "See `a\n@b` here.", "See `a\n@b` here."},
		{"code span ends at a blank line", "A ` stray\n\n@b `", "A ` stray\n\n`@b` `"},
		{"fenced block", "```go\n@a\n```\n~~~~\n@b\n~~~~\n@c", "```go\n@a\n```\n~~~~\n@b\n~~~~\n`@c`"},
		{"unclosed fence", "```\n@a\n", "```\n@a\n"},
		{"escaped backtick", "\\`@a\\`", "\\``@a`\\`"},
		{"URL", "https://medium.com/@someone/post", "https://medium.com/@someone/post"},
		{"no login", "@ and @-x", "@ and @-x"},
		{"already defused", "`@someone`", "`@someone`"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := perch.DefuseMentions(tt.in); got != tt.want {
				t.Fatalf("DefuseMentions(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
