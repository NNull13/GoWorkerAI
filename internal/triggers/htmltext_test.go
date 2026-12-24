package triggers

import (
	"strings"
	"testing"
	"time"
)

func TestHTMLText(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, html, want string }{
		{"blocks", "<html><head><title>T</title><style>p{}</style></head><body><h1>Order 7</h1>\n<p>Two\nlines<br>and a break</p><div>End</div></body></html>", "Order 7\n\nTwo lines\nand a break\n\nEnd"},
		{"table", "<table><tr><th>Item</th><th>Price</th></tr><tr><td>Desk</td><td>$ 120</td></tr></table>", "Item Price\nDesk $ 120"},
		{"list", "<ul><li>one</li><li>two</li></ul>", "- one\n- two"},
		{"two breaks", "Hi,<br><br><br>text", "Hi,\n\ntext"},
		{"part of a word", "un<b>believ</b>able and <i>so</i> on", "unbelievable and so on"},
		{"entities", "a&ntilde;o &amp; 5 &lt; 6 &euro;&nbsp;&nbsp;x", "año & 5 < 6 € x"},
		{"escaped markup is text", "&lt;script&gt;x&lt;/script&gt;", "<script>x</script>"},
		{"hidden", "a<script>if (1 < 2) { x(\"</p>\") }</script >b<!-- <p>no</p> -->c", "abc"},
		{"link", `See <a class="x" href="https://example.com/d/1">the document</a>.`, "See the document (https://example.com/d/1)."},
		{"link with its own address", `<a href="https://example.com/a">example.com/a</a>`, "example.com/a"},
		{"link of another kind", `<a href="javascript:x()">here</a> <a href="mailto:a@b.c">there</a>`, "here there"},
		{"link with an entity", `<a href="https://example.com/?a=1&amp;b=2">here</a>`, "here (https://example.com/?a=1&b=2)"},
		{"link of an image", `<a href="https://example.com/"><img src="x.png"></a>text`, "text"},
		{"tracking link", `<a href="https://t.example.com/` + strings.Repeat("x", maxLinkBytes) + `">Offer</a>`, "Offer"},
		{"quoted end of tag", `<img alt="a > b">text`, "text"},
		{"apostrophe in a tag", `<p class=x don't>text</p>`, "text"},
		{"not a tag", "a < b and c <3 d", "a < b and c <3 d"},
		{"invisible filling", "Hi<div>&zwnj;&#847; &zwnj;&#847;</div>there", "Hi\nthere"},
		{"unclosed", "text <b", "text"},
		{"empty", "", ""},
	} {
		if got := htmlText(tt.html); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// A mail comes from outside, so no markup may keep the daemon busy.
func TestHTMLTextIsLinear(t *testing.T) {
	// Each takes under a tenth of a second. What grows with the square of the
	// size takes minutes, so a slow computer does not matter.
	const limit = 30 * time.Second
	for _, piece := range []string{"<", "<a", "<a href='", "<!--", "</", "<style></", "<p>", "<a href=https://x.y>w</a>", `<a x="`, "&", " \n", "<li>"} {
		start := time.Now()
		htmlText(strings.Repeat(piece, maxMailRead/len(piece)))
		if took := time.Since(start); took > limit {
			t.Errorf("%q took %s", piece, took)
		}
	}
}

func FuzzHTMLText(f *testing.F) {
	f.Add("<p>a</p><a href='https://x.y'>b</a><!-- c")
	f.Fuzz(func(t *testing.T, document string) {
		if text := htmlText(document); strings.TrimSpace(text) != text {
			t.Errorf("text of %q has spaces around: %q", document, text)
		}
	})
}
