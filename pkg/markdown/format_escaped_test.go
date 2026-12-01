package markdown

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// nbsp is the space FormatEscaped writes after an escaped character.
const nbsp = "\u00a0"

// atUser writes a mention of a user as <at id/>, and leaves others.
func atUser(a otogi.Annotation) (string, bool) {
	id, ok := strings.CutPrefix(a.Target, "user:")
	if !ok {
		return "", false
	}
	return "<at " + id + "/>", true
}

func TestFormatEscaped(t *testing.T) {
	t.Parallel()
	bold, code, link, mention, quote := otogi.AnnotationBold, otogi.AnnotationCode, otogi.AnnotationLink, otogi.AnnotationMention, otogi.AnnotationBlockQuote
	cases := []struct {
		name string
		in   *otogi.RichText
		want string
	}{
		{"symbols", rich("a\\b`c*d_e~f<g>h#i|j"), `a\\b\` + "`" + `c\*d\_e\~f\<g\>h\#i\|j`},
		{"brackets stay, ]( breaks", rich("[x](y), ![p](q) and [z] (w)"), `[x]\(y), ![p]\(q) and [z] (w)`},
		{"line starts", rich("- a\n+ b\n1. c\n  - d\n12. e\n> f\n# g"),
			`\-` + nbsp + "a\n" + `\+` + nbsp + "b\n" + `1\.` + nbsp + "c\n  " + `\-` + nbsp + "d\n" + `12\.` + nbsp + "e\n" + `\>` + nbsp + "f\n" + `\#` + nbsp + "g"},
		{"not at a line start", rich("a - b + c 1. d, 3 2. e"), "a - b + c 1. d, 3 2. e"},
		{"space after an escape", rich("a* b, a *b, a*  b"), `a\*` + nbsp + `b, a \*b, a\*` + nbsp + " b"},
		{"code span as is", rich("x ", mark{code, "", "a*b_c"}), "x `a*b_c`"},
		{"code block as is", rich(mark{otogi.AnnotationPreformatted, "", "x*y\n- z"}), "```\nx*y\n- z\n```"},
		{"link URL as is, its text escaped", rich(mark{link, "https://x.example/a_b*c", "a*b"}), `[a\*b](https://x.example/a_b*c)`},
		{"link text brackets stay", rich(mark{link, "u", "a [b]"}), "[a [b]](u)"},
		{"markup is not escaped", rich(mark{bold, "", "b"}, " *"), `**b** \*`},
		{"space after markup stays", rich(mark{bold, "", "a*"}, " b"), `**a\*** b`},
		{"line start after a code block", rich(mark{otogi.AnnotationPreformatted, "", "x"}, "- y"), "```\nx\n```\n" + `\-` + nbsp + "y"},
		{"mention", rich("hi ", mark{mention, "user:A", "@小明"}, " ok"), "hi <at A/> ok"},
		{"mention kept", rich(mark{mention, "group:G", "@a_b"}, " ok"), `@a\_b ok`},
		{"mention in a quote", rich(mark{quote, "", []any{mark{mention, "user:A", "@小明"}, " 确实"}}), "> <at A/> 确实"},
		{"no line start after a mention", rich(mark{mention, "user:A", "@a"}, "- b 1. c"), "<at A/>- b 1. c"},
		{"mention after an escape", rich("a* ", mark{mention, "user:A", "@a"}), `a\*` + nbsp + "<at A/>"},
		{"mention in code", rich(mark{code, "", mark{mention, "user:A", "@a"}}), "`@a`"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := FormatEscaped(c.in.String(), c.in.Annotations(), atUser); got != c.want {
				t.Errorf("FormatEscaped:\n%q\nwant:\n%q", got, c.want)
			}
		})
	}
}

// TestFormatEscapedMentions checks that each mention outside code is asked
// about once, and that the order the annotations come in does not matter.
func TestFormatEscapedMentions(t *testing.T) {
	t.Parallel()
	in := rich("> ", mark{otogi.AnnotationMention, "user:A", "@a"}, " and ", mark{otogi.AnnotationBold, "", []any{"b ", mark{otogi.AnnotationMention, "user:B", "@b"}}},
		" ", mark{otogi.AnnotationCode, "", mark{otogi.AnnotationMention, "user:C", "@c"}})
	var asked []string
	count := func(a otogi.Annotation) (string, bool) {
		asked = append(asked, a.Target)
		return atUser(a)
	}
	want := FormatEscaped(in.String(), in.Annotations(), count)
	if !slices.Equal(asked, []string{"user:A", "user:B"}) {
		t.Errorf("asked about %v, want user:A and user:B once each", asked)
	}
	reversed := slices.Clone(in.Annotations())
	slices.Reverse(reversed)
	if got := FormatEscaped(in.String(), reversed, atUser); got != want {
		t.Errorf("with the annotations reversed:\n%q\nwant:\n%q", got, want)
	}
	if want != `\>`+nbsp+"<at A/> and **b <at B/>** `@c`" {
		t.Errorf("FormatEscaped = %q", want)
	}
}

// FuzzFormatEscaped checks that FormatEscaped never panics and only adds:
// the text comes back out, in order, a space perhaps as a no-break space.
func FuzzFormatEscaped(f *testing.F) {
	f.Add("- a* b\n1. [x](y) #c", 0, 5, 3, 7, 2, 9)
	f.Add("日本語 > _a_\n\n```", 1, 3, 0, 12, 5, 6)
	kinds := []otogi.AnnotationKind{
		otogi.AnnotationBold, otogi.AnnotationItalic, otogi.AnnotationStrike, otogi.AnnotationCode,
		otogi.AnnotationLink, otogi.AnnotationPreformatted, otogi.AnnotationBlockQuote, otogi.AnnotationMention,
	}
	f.Fuzz(func(t *testing.T, text string, a, b, c, d, e, g int) {
		if !utf8.ValidString(text) {
			return
		}
		var annotations []otogi.Annotation
		nums := []int{a, b, c, d, e, g}
		for i := 0; i+1 < len(nums); i += 2 {
			start, end := boundary(text, nums[i]), boundary(text, nums[i+1])
			if start > end {
				start, end = end, start
			}
			annotations = append(annotations, otogi.Annotation{Offset: start, Length: end - start, Kind: kinds[abs(nums[i]+nums[i+1])%len(kinds)], Target: "u"})
		}
		out := FormatEscaped(text, annotations, nil)
		rest := out
		for _, r := range text {
			i := strings.IndexRune(rest, r)
			if r == ' ' {
				if j := strings.Index(rest, nbsp); j >= 0 && (i < 0 || j < i) {
					i, r = j, '\u00a0'
				}
			}
			if i < 0 {
				t.Fatalf("FormatEscaped(%q, %+v) = %q lost %q", text, annotations, out, r)
			}
			rest = rest[i+utf8.RuneLen(r):]
		}
	})
}
