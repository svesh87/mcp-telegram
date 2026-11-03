package telegram

import (
	"strings"
	"testing"
)

func TestCheckText(t *testing.T) {
	html := TextOptions{ParseMode: ParseModeHTML}
	good := []string{
		`<b>Digest</b> for <i>October</i>: <a href="https://t.me/c/1/2">case</a> &amp; more`,
		`<strong>a</strong><em>b</em><ins>c</ins><strike>d</strike><del>e</del><u>f</u><s>g</s>`,
		`<pre><code class="language-go">x &lt; y</code></pre> <code>z</code>`,
		`<blockquote expandable>quote <b>bold</b></blockquote> <tg-spoiler>s</tg-spoiler>`,
		`<span class="tg-spoiler">s</span> 2 > 1 &#1046;&#x416; &quot;q&quot;`,
		`<B>upper</B> <a href='x'>single</a>`,
	}
	for _, text := range good {
		if err := CheckText(text, html); err != nil {
			t.Errorf("%q was refused: %v", text, err)
		}
	}

	bad := map[string]string{
		`a < b`:                             "starts no tag",
		`fish & chips`:                      "bare &",
		`&nbsp;`:                            "bare &",
		`&#0;`:                              "not a character",
		`&#xD800;`:                          "not a character",
		`<b>open`:                           "never closed",
		`<b><i>x</b></i>`:                   "not open",
		`</b>`:                              "not open",
		`<b x="1">x</b>`:                    "does not take",
		`</b x="1">`:                        "has attributes",
		`<div>x</div>`:                      "not a tag Telegram reads",
		`<a>x</a>`:                          "needs an href",
		`<span>x</span>`:                    "tg-spoiler",
		`<code class="x">x</code>`:          "language-",
		`<code><b>x</b></code>`:             "inside <code>",
		`<pre><b>x</b></pre>`:               "inside <pre>",
		`<a href="x"><a href="y">x</a></a>`: "<a> inside <a>",
		`<blockquote><blockquote>x</blockquote></blockquote>`: "inside <blockquote>",
		`<b></b>  `: "empty",
	}
	for text, want := range bad {
		if err := CheckText(text, html); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}

	// Plain text is not parsed, only measured.
	if err := CheckText("a < b & c", TextOptions{}); err != nil {
		t.Errorf("plain text was parsed: %v", err)
	}
	if err := CheckText("x", TextOptions{ParseMode: "Markdown"}); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Errorf("Markdown: %v", err)
	}

	// The limit counts what is shown, in UTF-16 units: tags are free, an emoji is two.
	if err := CheckText("<b>"+strings.Repeat("a", MaxTextLength)+"</b>", html); err != nil {
		t.Errorf("4096 shown characters were refused: %v", err)
	}
	err := CheckText(strings.Repeat("😀", MaxTextLength/2+1), TextOptions{})
	if err == nil || !strings.Contains(err.Error(), "4098 characters") || !strings.Contains(err.Error(), "at most 4096") {
		t.Errorf("a long text: %v", err)
	}
}
