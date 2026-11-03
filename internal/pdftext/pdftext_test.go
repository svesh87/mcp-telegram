package pdftext

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// pdf writes a file of numbered objects, as a producer would without the cross-reference
// table, which this package does not need.
func pdf(objects ...string) []byte {
	var out bytes.Buffer
	out.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	for i, body := range objects {
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, body)
	}
	out.WriteString("trailer\n<< /Root 1 0 R >>\n%%EOF\n")
	return out.Bytes()
}

// numbered writes objects under the numbers given.
func numbered(objects map[int]string) []byte {
	var out bytes.Buffer
	out.WriteString("%PDF-1.7\n")
	for number := 0; number <= 100; number++ {
		if body, ok := objects[number]; ok {
			fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", number, body)
		}
	}
	return out.Bytes()
}

func stream(dict, content string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(content), content)
}

func deflated(content string) string {
	var buffer bytes.Buffer
	writer := zlib.NewWriter(&buffer)
	_, _ = writer.Write([]byte(content))
	_ = writer.Close()
	return stream("/Filter /FlateDecode", buffer.String())
}

func extract(t *testing.T, data []byte) Result {
	t.Helper()
	result, err := Extract(data, 200<<10)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	return result
}

// The plain case: a Western font, literal strings with escapes, a line move between them.
func TestASimplePage(t *testing.T) {
	data := pdf(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
		stream("", `BT /F1 12 Tf 72 700 Td (Hello, World) Tj 0 -14 Td (Second \(line\) caf\351 \226 ok) Tj ET`),
	)

	result := extract(t, data)
	if result.Pages != 1 || result.Text != "Hello, World\nSecond (line) café – ok" {
		t.Errorf("the page reads %q (%d pages)", result.Text, result.Pages)
	}
	if !strings.HasPrefix(result.Summary(), "text extracted, 1 pages") {
		t.Errorf("the summary is %q", result.Summary())
	}
}

// A compressed content stream, words spaced by kerning gaps, the other show operators.
func TestCompressedContentAndOperators(t *testing.T) {
	content := "BT /F1 10 Tf 1 0 0 1 50 700 Tm [(Pri)20(ja)-300(va)] TJ " +
		"1 0 0 1 50 680 Tm (next) Tj T* (after star) Tj (quote) ' 2 0 (dquote) \" " +
		"BI /W 2 /H 2 /BPC 8 /CS /G ID \x00\xff\x10) EI " +
		"<48 49> Tj ET"
	data := pdf(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] >>",
		"<< /Type /Page /Resources << /Font << /F1 4 0 R >> >> /Contents [5 0 R] >>",
		"<< /Type /Font /Subtype /Type1 >>",
		deflated(content),
	)

	lines := strings.Split(extract(t, data).Text, "\n")
	// The inline image is passed over; the hex string follows with no move, so no space.
	want := []string{"Prija va", "next", "after star", "quote", "dquoteHI"}
	if strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Errorf("the page reads %q, want %q", lines, want)
	}
}

// Cyrillic and Serbian Latin as banks send them: a Type0 font, two-byte codes, a ToUnicode
// map with single codes and ranges.
func TestToUnicode(t *testing.T) {
	cmap := `/CIDInit /ProcSet findresource begin
12 dict begin begincmap
1 begincodespacerange <0000> <FFFF> endcodespacerange
2 beginbfchar
<0001> <041F>
<0002> <0440>
endbfchar
2 beginbfrange
<0003> <0005> <0438>
<0006> <0007> [<0160> <0111>]
endbfrange
endcmap end end`
	data := pdf(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Resources << /Font << /F2 4 0 R >> >> >>",
		"<< /Type /Page /Parent 2 0 R /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /ToUnicode 6 0 R >>",
		deflated("BT /F2 11 Tf 10 10 Td <0001000200030004> Tj [<0006>-500<0007>] TJ ET"),
		deflated(cmap),
	)

	// Resources come from the page tree, as the page has none of its own.
	if text := extract(t, data).Text; text != "ПрийŠ đ" {
		t.Errorf("the page reads %q", text)
	}
}

// Objects packed in an object stream, pages in the order of the page tree.
func TestObjectStreamsAndPageOrder(t *testing.T) {
	packed := []string{
		"<< /Type /Pages /Kids [5 0 R 4 0 R] >>",
		"<< /Type /Page /Resources << /Font << /F1 7 0 R >> >> /Contents 9 0 R >>",
		"<< /Type /Page /Resources << /Font << /F1 7 0 R >> >> /Contents 8 0 R >>",
	}
	var header, body strings.Builder
	for i, object := range packed {
		fmt.Fprintf(&header, "%d %d ", i+3, body.Len())
		body.WriteString(object + "\n")
	}
	objStm := header.String()
	first := len(objStm)
	var compressed bytes.Buffer
	writer := zlib.NewWriter(&compressed)
	_, _ = writer.Write([]byte(objStm + body.String()))
	_ = writer.Close()

	// Objects 3 to 5 live only in the object stream, as a producer writes them.
	data := numbered(map[int]string{
		1: "<< /Type /Catalog /Pages 3 0 R >>",
		2: fmt.Sprintf("<< /Type /ObjStm /N 3 /First %d /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream",
			first, compressed.Len(), compressed.String()),
		7: "<< /Type /Font /Subtype /Type1 >>",
		8: stream("", "BT /F1 9 Tf (page one) Tj ET"),
		9: stream("", "BT /F1 9 Tf (page two) Tj ET"),
	})

	result := extract(t, data)
	if result.Pages != 2 || result.Text != "page one\n\npage two" {
		t.Errorf("the pages read %q (%d)", result.Text, result.Pages)
	}
}

func TestPagesWithoutATree(t *testing.T) {
	data := pdf(
		"<< /Type /Page /Contents 2 0 R >>",
		stream("/Filter /ASCIIHexDecode", "425420286865782920546a204554>"),
	)
	if text := extract(t, data).Text; text != "hex" {
		t.Errorf("a page without a tree reads %q", text)
	}
}

func TestWhatCannotBeRead(t *testing.T) {
	if _, err := Extract([]byte("hello"), 10); err == nil {
		t.Error("a non-PDF was read")
	}
	if _, err := Extract(pdf("<< /Encrypt 2 0 R >>"), 10); !errors.Is(err, ErrEncrypted) {
		t.Errorf("an encrypted PDF: %v", err)
	}

	// A scan: a page with an image and no text.
	scan := pdf(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] >>",
		"<< /Type /Page /Contents 4 0 R >>",
		stream("/Filter /DCTDecode", "\xff\xd8\xff"),
	)
	result := extract(t, scan)
	if result.Text != "" || !strings.HasPrefix(result.Summary(), "no extractable text in 1 pages") {
		t.Errorf("a scan: %q, %q", result.Text, result.Summary())
	}

	// A broken compressed stream is skipped, not fatal.
	broken := pdf(
		"<< /Type /Page /Contents 2 0 R >>",
		stream("/Filter /FlateDecode", "not zlib at all"),
	)
	if _, err := Extract(broken, 10); err != nil {
		t.Errorf("a broken stream stopped the read: %v", err)
	}
}

func TestTheCap(t *testing.T) {
	long := strings.Repeat("(Ж) Tj ", 50)
	data := pdf(
		"<< /Type /Page /Contents 2 0 R >>",
		stream("", "BT "+long+"ET"),
		"<< /Type /Page /Contents 4 0 R >>",
		stream("", "BT (second) Tj ET"),
	)
	result, err := Extract(data, 25)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Truncated || len(result.Text) > 25 || !strings.Contains(result.Summary(), "cut") {
		t.Errorf("a capped read: %d bytes, truncated %v", len(result.Text), result.Truncated)
	}
}

func TestHelpers(t *testing.T) {
	if got := dictValue("<< /A << /B 1 >> /C [1 2] /D (x>>y) /E 5 0 R /F /G >>", "E"); got != "5 0 R" {
		t.Errorf("a reference reads %q", got)
	}
	if got := dictValue("<< /A << /B 1 >> /C [1 (]) 2] >>", "C"); got != "[1 (]) 2]" {
		t.Errorf("an array reads %q", got)
	}
	if got := dictValue("<< /A << /B 1 >> >>", "B"); got != "" {
		t.Errorf("a nested key was read as the outer one: %q", got)
	}
	// An odd last digit is followed by a zero, as the format says.
	if got := string(hexBytes("4 1 4>ignored")); got != "A@" {
		t.Errorf("hex with spaces and an odd digit reads %q", got)
	}
	if winAnsi(0x81) != 0x81 || winAnsi(0x80) != '€' {
		t.Error("the Western encoding is wrong")
	}
	if got := (*font)(nil).decode([]byte("ab")); got != "ab" {
		t.Errorf("no font decodes %q", got)
	}
	two := &font{width: 2}
	if got := two.decode([]byte{0x04, 0x1f, 0x00, 0x01}); got != "П" || two.unmapped != 2 {
		t.Errorf("two-byte codes without a map decode %q, %d unmapped", got, two.unmapped)
	}
	mapped := &font{width: 2, toUnicode: map[uint32]string{0x0102: "ж"}}
	if got := mapped.decode([]byte{0x01, 0x02, 0x00, 0x07}); got != "ж" || mapped.unmapped != 1 {
		t.Errorf("a two-byte map decodes %q, %d unmapped", got, mapped.unmapped)
	}
	if got := utf16Text("D83DDE00"); got != "😀" {
		t.Errorf("a surrogate pair reads %q", got)
	}
}

// A simple font with no ToUnicode map that names its glyphs in /Differences, as subset
// fonts of Serbian and Russian documents do: the names give the text, Cyrillic in both the
// newer and the afii names, Serbian Latin from Latin Extended-A.
func TestDifferences(t *testing.T) {
	data := numbered(map[int]string{
		1: "<< /Type /Catalog /Pages 2 0 R >>",
		2: "<< /Type /Pages /Kids [3 0 R] >>",
		3: "<< /Type /Page /Resources << /Font << /F1 4 0 R /F2 6 0 R >> >> /Contents 8 0 R >>",
		4: "<< /Type /Font /Subtype /Type1 /Encoding 5 0 R >>",
		5: "<< /Type /Encoding /BaseEncoding /WinAnsiEncoding /Differences [1 /Acyrillic /ecyrillic " +
			"/afii10106 /space 5 /scaron /dcroat /Ccaron /f_i /a.sc /uni0416 /u0436 /g17] >>",
		6: "<< /Type /Font /Subtype /TrueType /Encoding << /Differences 7 0 R >> >>",
		7: "[65 /zcaron]",
		8: stream("", "BT /F1 10 Tf (\x01\x02\x03\x04) Tj 0 -12 Td (\x05\x06\x07\x08\x09\x0a\x0b) Tj "+
			"0 -12 Td (\x0cok) Tj 0 -12 Td /F2 10 Tf (AB) Tj ET"),
	})

	result := extract(t, data)
	if result.Unreadable || result.Text != "Аєљ\nšđČfiaЖж\nok\nžB" {
		t.Errorf("the page reads %q (unreadable %v)", result.Text, result.Unreadable)
	}
}

// The file this was written for: a font with neither a text map nor glyph names, whose
// codes are glyph numbers. What comes out is noise, so the read answers no text and why.
func TestGlyphNumbersAreNotText(t *testing.T) {
	simple := numbered(map[int]string{
		1: "<< /Type /Catalog /Pages 2 0 R >>",
		2: "<< /Type /Pages /Kids [3 0 R] >>",
		3: "<< /Type /Page /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
		4: "<< /Type /Font /Subtype /TrueType /BaseFont /ABCDEF+Arial >>",
		5: stream("", "BT /F1 10 Tf (\x1f\x1e\x03\x11\x1f\x05\x1e\x02 a) Tj ET"),
	})
	result := extract(t, simple)
	if !result.Unreadable || result.Text != "" || result.Summary() != UnreadableNote {
		t.Errorf("glyph numbers read as %q, %q", result.Text, result.Summary())
	}

	// Two-byte codes with no map read as UTF-16 come out as letters of some script, which
	// the share of letters cannot tell from words; that they had no map can.
	cid := numbered(map[int]string{
		1: "<< /Type /Catalog /Pages 2 0 R >>",
		2: "<< /Type /Pages /Kids [3 0 R] >>",
		3: "<< /Type /Page /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
		4: "<< /Type /Font /Subtype /Type0 /Encoding /Identity-H >>",
		5: stream("", "BT /F1 10 Tf <4E2D56FD8A9E> Tj ET"),
	})
	if result := extract(t, cid); !result.Unreadable || result.Text != "" {
		t.Errorf("glyph ids read as %q", result.Text)
	}

	// Mostly noise that still decodes to characters is caught by its share of them.
	if share := readableShare("��a"); share >= minReadable {
		t.Errorf("noise counts as %.2f readable", share)
	}
	if share := readableShare(""); share != 1 {
		t.Errorf("an empty text counts as %.2f readable", share)
	}
}

func TestGlyphNames(t *testing.T) {
	cases := map[string]rune{
		"space": ' ', "asciitilde": '~', "ydieresis": 'ÿ', "zcaron": 'ž', "longs": 'ſ', "dcroat": 'đ',
		"Dslash": 'Đ', "Iocyrillic": 'Ё', "dzhecyrillic": 'џ', "IAcyrillic": 'Я', "iacyrillic": 'я',
		"afii10017": 'А', "afii10049": 'Я', "afii10097": 'я', "afii10071": 'ё', "afii10193": 'џ',
		"afii10145": 'Џ', "quotedblright": '”', "uni0161": 'š', "u1F600": '😀', "Q": 'Q',
	}
	for name, want := range cases {
		if got, ok := glyphText(name); !ok || got != string(want) {
			t.Errorf("%s reads %q", name, got)
		}
	}
	for _, name := range []string{"g17", "glyph3", "uniZZZZ", "uD800", "f_g12", ""} {
		if got, ok := glyphText(name); ok {
			t.Errorf("%q read as %q", name, got)
		}
	}
}
