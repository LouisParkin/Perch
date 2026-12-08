package perch

import (
	"regexp"
	"strings"
)

// GitHub notifies the owner of every @login, and every team in @org/team,
// that appears outside code in text it renders, including an @ written as \@
// or an HTML entity. Model-written text can carry one by accident (a role, a
// package such as @types/node), so Perch wraps each in a code span before the
// developer approves it.
var (
	atSign      = regexp.MustCompile(`^(?:@|\\@|&(?:#0*64|#[xX]0*40|commat);)`)
	mentionName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*(?:/[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9_-])?)?`)
	fenceOpen   = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	fenceClose  = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})[ \t]*$")
)

// defuseMentions wraps each live GitHub mention in text in backticks, leaving
// fenced code blocks and code spans as they are.
func defuseMentions(text string) string {
	var out, paragraph strings.Builder
	flush := func() {
		out.WriteString(defuseInline(paragraph.String()))
		paragraph.Reset()
	}
	fence := ""
	for _, line := range strings.SplitAfter(text, "\n") {
		bare := strings.TrimRight(line, "\r\n")
		switch {
		case fence != "":
			out.WriteString(line)
			if m := fenceClose.FindStringSubmatch(bare); m != nil && m[1][0] == fence[0] && len(m[1]) >= len(fence) {
				fence = ""
			}
		case fenceOpen.MatchString(bare):
			flush()
			fence = fenceOpen.FindStringSubmatch(bare)[1]
			out.WriteString(line)
		case strings.TrimSpace(bare) == "" || markdownHeading.MatchString(bare):
			// A code span cannot cross a blank line or a heading.
			flush()
			out.WriteString(defuseInline(line))
		default:
			paragraph.WriteString(line)
		}
	}
	flush()
	return out.String()
}

// defuseInline defuses the mentions in one paragraph outside its code spans.
func defuseInline(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		if strings.IndexByte("@\\&", s[i]) >= 0 && (i == 0 || !wordByte(s[i-1])) && !inURL(s, i) {
			// The escape or entity would render literally inside a code span.
			// Adjacent mentions share one span: a mention right after a
			// closing backtick is live.
			mentions := ""
			for {
				at := atSign.FindString(s[i:])
				name := mentionName.FindString(s[i+len(at):])
				if at == "" || name == "" {
					break
				}
				mentions += "@" + name
				i += len(at) + len(name)
			}
			if mentions != "" {
				out.WriteString("`" + mentions + "`")
				continue
			}
		}
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s):
			out.WriteString(s[i : i+2])
			i += 2
		case c == '`':
			run := backtickRun(s, i)
			end := i + run
			if closer := codeSpanEnd(s, end, run); closer >= 0 {
				end = closer
			}
			out.WriteString(s[i:end])
			i = end
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String()
}

func backtickRun(s string, i int) int {
	n := 0
	for i+n < len(s) && s[i+n] == '`' {
		n++
	}
	return n
}

// codeSpanEnd returns the end of the run of exactly run backticks that closes
// a code span opened before from, or -1 when nothing closes it.
func codeSpanEnd(s string, from, run int) int {
	for i := from; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		n := backtickRun(s, i)
		if n == run {
			return i + n
		}
		i += n
	}
	return -1
}

// wordByte excludes _ because GitHub renders _@login_ as emphasis around a
// live mention.
func wordByte(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z'
}

// inURL reports whether the @ at i is part of a URL, which GitHub links
// rather than treating as a mention, and which backticks would break.
func inURL(s string, i int) bool {
	start := strings.LastIndexAny(s[:i], " \t\r\n") + 1
	end := strings.IndexAny(s[i:], " \t\r\n")
	if end < 0 {
		end = len(s) - i
	}
	return strings.Contains(s[start:i+end], "://")
}
