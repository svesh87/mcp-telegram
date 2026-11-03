package telegram

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

// MaxTextLength is the most a message may hold, counted after formatting is taken out,
// in the UTF-16 units Telegram counts in.
const MaxTextLength = 4096

// ParseModeHTML is the one formatting this server sends.
const ParseModeHTML = "HTML"

// TextOptions says how a bot's text is to be shown.
type TextOptions struct {
	// ParseMode is "" for plain text or ParseModeHTML.
	ParseMode string
	// DisableLinkPreview keeps Telegram from showing a preview of the first link.
	DisableLinkPreview bool
}

// payload adds the options to a Bot API request.
func (o TextOptions) payload(fields map[string]any) {
	if o.ParseMode != "" {
		fields["parse_mode"] = o.ParseMode
	}
	if o.DisableLinkPreview {
		fields["link_preview_options"] = map[string]any{"is_disabled": true}
	}
}

// CheckText checks a text before it goes out: not empty, within MaxTextLength once its
// formatting is taken out, and for HTML well formed in the subset Telegram reads. Telegram
// would refuse a bad text too, but with "can't parse entities: ..." at a byte offset; this
// says what is wrong in words, before anything is sent.
func CheckText(text string, opts TextOptions) error {
	plain := text
	switch opts.ParseMode {
	case "":
	case ParseModeHTML:
		var err error
		if plain, err = htmlText(text); err != nil {
			return fmt.Errorf("the text is not HTML Telegram can read: %w", err)
		}
	default:
		return fmt.Errorf("parse_mode %q is not supported: use %q or none", opts.ParseMode, ParseModeHTML)
	}

	if strings.TrimSpace(plain) == "" {
		return errors.New("refusing to send an empty message")
	}
	if length := len(utf16.Encode([]rune(plain))); length > MaxTextLength {
		return fmt.Errorf("the text is %d characters once formatting is taken out; Telegram takes at most %d: "+
			"shorten it or split it into several messages", length, MaxTextLength)
	}
	return nil
}

// htmlTags are the tags of Telegram's HTML, by name, with the canonical name of each.
var htmlTags = map[string]string{
	"b": "b", "strong": "b", "i": "i", "em": "i", "u": "u", "ins": "u",
	"s": "s", "strike": "s", "del": "s", "a": "a", "code": "code", "pre": "pre",
	"blockquote": "blockquote", "tg-spoiler": "tg-spoiler", "span": "tg-spoiler",
}

var (
	entityPattern = regexp.MustCompile(`^&(lt|gt|amp|quot|#[0-9]{1,7}|#[xX][0-9a-fA-F]{1,6});`)
	tagPattern    = regexp.MustCompile(`^<(/?)([a-zA-Z][a-zA-Z0-9-]*)((?:\s+[a-zA-Z-]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s"'>]+))?)*)\s*>`)
	attrPattern   = regexp.MustCompile(`([a-zA-Z-]+)(?:\s*=\s*("[^"]*"|'[^']*'|[^\s"'>]+))?`)
)

// htmlText checks text as Telegram's HTML and answers what it shows, without the tags. A
// bare > is let through, as Telegram reads it; a bare < or & is not.
func htmlText(text string) (string, error) {
	var plain strings.Builder
	var open []string

	for i := 0; i < len(text); {
		switch text[i] {
		case '&':
			match := entityPattern.FindStringSubmatch(text[i:])
			if match == nil {
				return "", fmt.Errorf("a bare & at byte %d: write &amp;", i)
			}
			r, err := entityRune(match[1])
			if err != nil {
				return "", err
			}
			plain.WriteRune(r)
			i += len(match[0])

		case '<':
			match := tagPattern.FindStringSubmatch(text[i:])
			if match == nil {
				return "", fmt.Errorf("a < at byte %d that starts no tag: write &lt;", i)
			}
			closing, name := match[1] == "/", strings.ToLower(match[2])
			kind, ok := htmlTags[name]
			if !ok {
				return "", fmt.Errorf("<%s> is not a tag Telegram reads: use b, i, u, s, a href, code, pre, "+
					"blockquote or tg-spoiler", name)
			}

			if closing {
				if strings.TrimSpace(match[3]) != "" {
					return "", fmt.Errorf("</%s> has attributes", name)
				}
				if len(open) == 0 || open[len(open)-1] != kind {
					return "", fmt.Errorf("</%s> at byte %d closes a tag that is not open", name, i)
				}
				open = open[:len(open)-1]
			} else {
				if err := checkAttributes(name, match[3]); err != nil {
					return "", err
				}
				if err := checkNesting(kind, open); err != nil {
					return "", err
				}
				open = append(open, kind)
			}
			i += len(match[0])

		default:
			plain.WriteByte(text[i])
			i++
		}
	}

	if len(open) > 0 {
		return "", fmt.Errorf("<%s> is never closed", open[len(open)-1])
	}
	return plain.String(), nil
}

// entityRune reads one of the entities Telegram knows.
func entityRune(name string) (rune, error) {
	switch name {
	case "lt":
		return '<', nil
	case "gt":
		return '>', nil
	case "amp":
		return '&', nil
	case "quot":
		return '"', nil
	}
	digits, base := name[1:], 10
	if strings.HasPrefix(digits, "x") || strings.HasPrefix(digits, "X") {
		digits, base = digits[1:], 16
	}
	value, err := strconv.ParseInt(digits, base, 32)
	if err != nil || value <= 0 || value > 0x10FFFF || (value >= 0xD800 && value <= 0xDFFF) {
		return 0, fmt.Errorf("&%s; is not a character", name)
	}
	return rune(value), nil
}

// checkAttributes allows what each tag may carry: a link its href, a code block its
// language, a quote its expandable mark, a span only the spoiler class.
func checkAttributes(name, raw string) error {
	attrs := map[string]string{}
	for _, match := range attrPattern.FindAllStringSubmatch(raw, -1) {
		attrs[strings.ToLower(match[1])] = strings.Trim(match[2], `"'`)
	}

	allowed := map[string]bool{}
	switch name {
	case "a":
		if strings.TrimSpace(attrs["href"]) == "" {
			return errors.New("<a> needs an href")
		}
		allowed["href"] = true
	case "code":
		allowed["class"] = true
		if class, ok := attrs["class"]; ok && !strings.HasPrefix(class, "language-") {
			return fmt.Errorf("<code class=%q>: only a language-… class is read", class)
		}
	case "blockquote":
		allowed["expandable"] = true
	case "span":
		if attrs["class"] != "tg-spoiler" {
			return errors.New(`<span> is read only as <span class="tg-spoiler">`)
		}
		allowed["class"] = true
	}
	for attr := range attrs {
		if !allowed[attr] {
			return fmt.Errorf("<%s> does not take %s", name, attr)
		}
	}
	return nil
}

// checkNesting refuses what Telegram cannot nest: anything inside code, anything but code
// inside pre, a link inside a link, a quote inside a quote.
func checkNesting(kind string, open []string) error {
	if len(open) == 0 {
		return nil
	}
	parent := open[len(open)-1]
	switch {
	case parent == "code":
		return fmt.Errorf("<%s> inside <code>: code holds plain text only", kind)
	case parent == "pre" && kind != "code":
		return fmt.Errorf("<%s> inside <pre>: pre holds plain text or one <code>", kind)
	}
	for _, outer := range open {
		if outer == kind && (kind == "a" || kind == "blockquote" || kind == "pre") {
			return fmt.Errorf("<%s> inside <%s>", kind, kind)
		}
	}
	return nil
}
