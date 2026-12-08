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
		{"escaped", "\\@someone and \\@types/node", "`@someone` and `@types/node`"},
		{"decimal entity", "&#64;someone", "`@someone`"},
		{"zero-padded decimal entity", "&#064;someone", "`@someone`"},
		{"hex entity", "&#x40;a &#X40;b &#x0040;c", "`@a` `@b` `@c`"},
		{"named entity", "&commat;someone", "`@someone`"},
		{"escape or entity after a word", "dev\\@example.com dev&#64;example.com", "dev\\@example.com dev&#64;example.com"},
		{"escaped backslash", "\\\\@someone", "\\\\`@someone`"},
		{"underscore emphasis", "_@someone_", "_`@someone`_"},
		{"strong underscore emphasis", "__@someone__", "__`@someone`__"},
		{"escaped in underscore emphasis", "_\\@someone_", "_`@someone`_"},
		{"entity in underscore emphasis", "_&#64;someone_", "_`@someone`_"},
		{"underscore before", "foo_@x", "foo_`@x`"},
		{"adjacent", "\\@a\\@a &#64;b@c", "`@a@a` `@b@c`"},
		{"escaped and entity in code", "`\\@a &#64;b`", "`\\@a &#64;b`"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := perch.DefuseMentions(tt.in)
			if got != tt.want {
				t.Fatalf("DefuseMentions(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if again := perch.DefuseMentions(got); again != got {
				t.Fatalf("DefuseMentions is not idempotent: %q became %q", got, again)
			}
		})
	}
}
