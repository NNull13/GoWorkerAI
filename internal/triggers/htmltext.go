package triggers

import (
	"html"
	"regexp"
	"strings"
)

// maxLinkBytes leaves out the long links that only track who opens a mail.
const maxLinkBytes = 200

var (
	htmlLink = regexp.MustCompile(`(?i)\bhref\s*=\s*["']?(https?://[^"'\s>]+)`)
	spaceRun = regexp.MustCompile(`[\s\x{00a0}]+`)
	// invisible holds the characters that fill the preview of a mail.
	invisible = strings.NewReplacer("\u034f", "", "\u200b", "", "\u200c", "", "\ufeff", "", "\u00ad", "")
)

// htmlHidden are the elements whose content nobody reads.
var htmlHidden = map[string]bool{"script": true, "style": true, "title": true, "template": true}

// htmlBreaks says how many line ends keep an element apart from the text around.
var htmlBreaks = map[string]int{
	"address": 1, "article": 1, "blockquote": 1, "div": 1, "dd": 1, "dt": 1, "footer": 1, "form": 1, "header": 1, "hr": 1,
	"main": 1, "nav": 1, "ol": 1, "pre": 1, "section": 1, "table": 1, "tr": 1, "ul": 1, "li": 1,
	"p": 2, "h1": 2, "h2": 2, "h3": 2, "h4": 2, "h5": 2, "h6": 2,
}

// textLines joins words into lines. A break counts once there are words after it.
type textLines struct {
	strings.Builder
	breaks int
	space  bool
}

func (t *textLines) add(words string) {
	words = spaceRun.ReplaceAllString(invisible.Replace(html.UnescapeString(words)), " ")
	trimmed := strings.TrimSpace(words)
	if trimmed == "" {
		t.space = t.space || words != ""
		return
	}
	switch {
	case t.Len() == 0:
	case t.breaks > 0:
		t.WriteString(strings.Repeat("\n", min(t.breaks, 2)))
	case t.space || words[0] == ' ':
		t.WriteByte(' ')
	}
	t.WriteString(trimmed)
	t.breaks, t.space = 0, words[len(words)-1] == ' '
}

// htmlText returns the text that a person reads in a document, with a line per
// block and the address of each link after its words. It is for mail without a
// plain version, so it reads the markup once and never fails: what is not
// closed runs to the end.
func htmlText(document string) string {
	var text textLines
	var link string
	var linkStart int
	for document != "" {
		words, rest, found := strings.Cut(document, "<")
		text.add(words)
		if !found {
			break
		}
		if strings.HasPrefix(rest, "!--") {
			_, document, _ = strings.Cut(rest, "-->")
			continue
		}
		name, closing := htmlName(rest)
		if name == "" && !strings.HasPrefix(rest, "!") && !strings.HasPrefix(rest, "?") {
			// Not a tag, as in "a < b".
			text.add("<")
			document = rest
			continue
		}
		tag, after := cutTag(rest)
		document = after
		switch {
		case htmlHidden[name] && !closing:
			document = afterElement(after, name)
		case name == "a":
			if words := text.String()[min(linkStart, text.Len()):]; link != "" && words != "" && !strings.Contains(link, strings.TrimSpace(words)) {
				text.WriteString(" (" + link + ")")
			}
			link = ""
			if match := htmlLink.FindStringSubmatch(tag); match != nil && !closing && len(match[1]) <= maxLinkBytes {
				link, linkStart = html.UnescapeString(match[1]), text.Len()
			}
		case name == "br":
			text.breaks++
		case name == "td", name == "th":
			text.space = true
		default:
			text.breaks = max(text.breaks, htmlBreaks[name])
			if name == "li" && !closing {
				text.add("-")
				text.space = true
			}
		}
	}
	return text.String()
}

// htmlName reads the name of the tag that starts after a "<".
func htmlName(tag string) (name string, closing bool) {
	tag, closing = strings.CutPrefix(tag, "/")
	end := 0
	for end < len(tag) && (tag[end]|0x20 >= 'a' && tag[end]|0x20 <= 'z' || end > 0 && tag[end] >= '0' && tag[end] <= '9') {
		end++
	}
	return strings.ToLower(tag[:end]), closing
}

// cutTag splits what follows a "<" at the end of the tag. A ">" in a quoted
// attribute does not end it.
func cutTag(text string) (tag, rest string) {
	var quote byte
	for i := range len(text) {
		switch c := text[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '>':
			return text[:i], text[i+1:]
		case (c == '"' || c == '\'') && strings.HasSuffix(strings.TrimRight(text[:i], " "), "="):
			quote = c
		}
	}
	return text, ""
}

// afterElement returns what follows the end tag of a hidden element.
func afterElement(text, name string) string {
	for {
		_, rest, found := strings.Cut(text, "</")
		if !found {
			return ""
		}
		if len(rest) >= len(name) && strings.EqualFold(rest[:len(name)], name) {
			_, rest = cutTag(rest)
			return rest
		}
		text = rest
	}
}
