// Package pdftext pulls the text out of a PDF with the standard library alone.
//
// It is not a PDF reader. It finds the objects of a file, inflates what is compressed, walks
// the pages in order, and collects the strings the page contents show, decoded through each
// font's ToUnicode map when there is one, which is how the Cyrillic and Serbian Latin PDFs of
// banks and offices carry their text, or through the glyph names of a simple font's
// /Differences when it has no such map. Layout is guessed from line moves only. A scanned
// PDF has no text to pull, and says so by answering none; a PDF whose fonts give no way
// from glyphs to characters says so too, rather than answering glyph numbers as text.
package pdftext

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Result is what was pulled out.
type Result struct {
	Text      string
	Pages     int
	Truncated bool
	// Unreadable says the pages show glyphs whose fonts give no way to the characters:
	// the text is left empty rather than answered as noise.
	Unreadable bool
}

// UnreadableNote is what Summary says of a file whose fonts have no map to characters.
const UnreadableNote = "text not extractable: fonts without a Unicode map (needs OCR or a PDF-capable reader)"

// maxInflated caps what one stream may inflate to: a content stream is text and drawing
// operators, and a stream that inflates past this is not one worth reading.
const maxInflated = 64 << 20

// ErrEncrypted says the file is encrypted, and its strings cannot be read without keys.
var ErrEncrypted = errors.New("the PDF is encrypted")

// object is one indirect object: its dictionary, its stream when it has one.
type object struct {
	dict   string
	stream []byte
	value  string
}

// document is a parsed file.
type document struct {
	objects map[int]*object
	fonts   map[string]*font
}

var objectPattern = regexp.MustCompile(`(\d+)\s+(\d+)\s+obj\b`)

// Extract reads the text of a PDF, at most limit bytes of it.
func Extract(data []byte, limit int) (Result, error) {
	if !bytes.HasPrefix(bytes.TrimLeft(data, "\x00\t\r\n "), []byte("%PDF")) {
		return Result{}, errors.New("this is not a PDF")
	}
	if bytes.Contains(data, []byte("/Encrypt")) {
		return Result{}, ErrEncrypted
	}

	doc := &document{objects: map[int]*object{}, fonts: map[string]*font{}}
	doc.scan(data)
	doc.expandObjectStreams()

	pages := doc.pages()
	var out strings.Builder
	result := Result{Pages: len(pages)}
	for i, page := range pages {
		text := doc.pageText(page)
		if i > 0 && out.Len() > 0 {
			out.WriteString("\n\n")
		}
		out.WriteString(text)
		if out.Len() >= limit {
			result.Truncated = true
			break
		}
	}

	text := strings.TrimSpace(out.String())
	if len(text) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text, result.Truncated = text[:cut], true
	}

	// Fonts without a text map show glyph numbers, and what comes out of them is noise
	// that would only mislead the reader: such a file answers no text, and says why.
	shown, unmapped := 0, 0
	for _, f := range doc.fonts {
		shown, unmapped = shown+f.shown, unmapped+f.unmapped
	}
	if unmapped*2 > shown || readableShare(text) < minReadable {
		result.Unreadable, text = true, ""
	}
	result.Text = text
	return result, nil
}

// minReadable is the least share of letters, digits, spaces and punctuation in a text
// taken for words.
const minReadable = 0.6

// readableShare answers what share of the characters of text are letters, digits, spaces,
// punctuation or symbols; an empty text counts as readable.
func readableShare(text string) float64 {
	total, readable := 0, 0
	for _, r := range text {
		total++
		if r == utf8.RuneError || unicode.Is(unicode.Co, r) {
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) ||
			unicode.IsMark(r) {
			readable++
		}
	}
	if total == 0 {
		return 1
	}
	return float64(readable) / float64(total)
}

// scan finds every "N G obj ... endobj" in the file. Objects defined twice (incremental
// updates) keep the later one, as a reader would.
func (d *document) scan(data []byte) {
	matches := objectPattern.FindAllSubmatchIndex(data, -1)
	for i, match := range matches {
		number, err := strconv.Atoi(string(data[match[2]:match[3]]))
		if err != nil {
			continue
		}
		start := match[1]
		end := len(data)
		if i+1 < len(matches) {
			end = matches[i+1][0]
		}
		body := data[start:end]
		if cut := bytes.Index(body, []byte("endobj")); cut >= 0 {
			// A stream may hold the word itself; endstream comes first then.
			if streamAt := bytes.Index(body, []byte("stream")); streamAt < 0 || streamAt > cut {
				body = body[:cut]
			}
		}
		d.objects[number] = parseObject(body)
	}
}

// parseObject splits an object into its dictionary and its stream.
func parseObject(body []byte) *object {
	obj := &object{}
	at := bytes.Index(body, []byte("stream"))
	if at < 0 || bytes.HasPrefix(body[max(at-3, 0):], []byte("end")) {
		obj.value = strings.TrimSpace(string(body))
		obj.dict = obj.value
		return obj
	}

	obj.dict = string(body[:at])
	data := body[at+len("stream"):]
	if bytes.HasPrefix(data, []byte("\r\n")) {
		data = data[2:]
	} else if len(data) > 0 && (data[0] == '\n' || data[0] == '\r') {
		data = data[1:]
	}

	if length, ok := directInt(obj.dict, "Length"); ok && length >= 0 && length <= len(data) &&
		bytes.Contains(data[length:min(length+32, len(data))], []byte("endstream")) {
		data = data[:length]
	} else if end := bytes.LastIndex(data, []byte("endstream")); end >= 0 {
		data = bytes.TrimRight(data[:end], "\r\n")
	}
	obj.stream = data
	return obj
}

// decoded inflates a stream as its filters say. Filters this package does not know leave
// the stream unread.
func (d *document) decoded(obj *object) []byte {
	if obj == nil || obj.stream == nil {
		return nil
	}
	filters := d.names(obj.dict, "Filter")
	data := obj.stream
	for _, filter := range filters {
		switch filter {
		case "FlateDecode", "Fl":
			inflated, err := inflate(data)
			if err != nil {
				return nil
			}
			data = inflated
		case "ASCIIHexDecode", "AHx":
			data = hexBytes(string(data))
		default:
			return nil
		}
	}
	return data
}

func inflate(data []byte) ([]byte, error) {
	var reader io.Reader
	if z, err := zlib.NewReader(bytes.NewReader(data)); err == nil {
		reader = z
	} else if len(data) > 2 {
		reader = flate.NewReader(bytes.NewReader(data[2:]))
	} else {
		return nil, err
	}
	out, err := io.ReadAll(io.LimitReader(reader, maxInflated))
	if len(out) > 0 {
		// A stream cut short at its end still holds all it inflated so far.
		return out, nil
	}
	return out, err
}

// expandObjectStreams reads the objects packed in object streams (PDF 1.5 and later).
func (d *document) expandObjectStreams() {
	for _, obj := range d.snapshot() {
		if d.name(obj.dict, "Type") != "ObjStm" {
			continue
		}
		data := d.decoded(obj)
		count, _ := directInt(obj.dict, "N")
		first, ok := directInt(obj.dict, "First")
		if data == nil || !ok || first > len(data) {
			continue
		}

		header := strings.Fields(string(data[:first]))
		type entry struct{ number, offset int }
		var entries []entry
		for i := 0; i+1 < len(header) && len(entries) < count; i += 2 {
			number, err1 := strconv.Atoi(header[i])
			offset, err2 := strconv.Atoi(header[i+1])
			if err1 == nil && err2 == nil {
				entries = append(entries, entry{number, offset})
			}
		}
		for i, e := range entries {
			start := first + e.offset
			end := len(data)
			if i+1 < len(entries) {
				end = first + entries[i+1].offset
			}
			if start < 0 || start > end || end > len(data) {
				continue
			}
			if _, exists := d.objects[e.number]; !exists {
				value := strings.TrimSpace(string(data[start:end]))
				d.objects[e.number] = &object{dict: value, value: value}
			}
		}
	}
}

func (d *document) snapshot() []*object {
	list := make([]*object, 0, len(d.objects))
	for _, obj := range d.objects {
		list = append(list, obj)
	}
	return list
}

// pages walks the page tree from the catalog, in order. A file whose tree cannot be found
// gives its page objects in the order of their numbers.
func (d *document) pages() []*object {
	var root *object
	for number := 0; number <= d.maxNumber(); number++ {
		if obj := d.objects[number]; obj != nil && d.name(obj.dict, "Type") == "Catalog" {
			root = d.resolve(dictValue(obj.dict, "Pages"))
			break
		}
	}

	var pages []*object
	seen := map[*object]bool{}
	var walk func(node *object, inherited string)
	walk = func(node *object, inherited string) {
		if node == nil || seen[node] || len(pages) > 10000 {
			return
		}
		seen[node] = true
		resources := dictValue(node.dict, "Resources")
		if resources == "" {
			resources = inherited
		}
		switch d.name(node.dict, "Type") {
		case "Pages":
			for _, kid := range refs(dictValue(node.dict, "Kids")) {
				walk(d.objects[kid], resources)
			}
		case "Page":
			if dictValue(node.dict, "Resources") == "" && inherited != "" {
				// Resources inherited from the page tree go inside the page's dictionary.
				dict := strings.TrimSpace(node.dict)
				if strings.HasSuffix(dict, ">>") {
					dict = dict[:len(dict)-2] + " /Resources " + inherited + " >>"
				}
				node = &object{dict: dict, stream: node.stream}
			}
			pages = append(pages, node)
		}
	}
	walk(root, "")

	if len(pages) == 0 {
		for number := 0; number <= d.maxNumber(); number++ {
			if obj := d.objects[number]; obj != nil && d.name(obj.dict, "Type") == "Page" {
				pages = append(pages, obj)
			}
		}
	}
	return pages
}

func (d *document) maxNumber() int {
	highest := 0
	for number := range d.objects {
		highest = max(highest, number)
	}
	return highest
}

// pageText reads the text one page shows.
func (d *document) pageText(page *object) string {
	var content bytes.Buffer
	contents := dictValue(page.dict, "Contents")
	if ids := refs(contents); len(ids) > 0 {
		for _, id := range ids {
			obj := d.objects[id]
			if obj != nil && obj.stream == nil {
				// An array of contents behind a reference.
				for _, inner := range refs(obj.value) {
					content.Write(d.decoded(d.objects[inner]))
					content.WriteByte('\n')
				}
				continue
			}
			content.Write(d.decoded(obj))
			content.WriteByte('\n')
		}
	}

	fonts := d.pageFonts(page)
	return render(content.Bytes(), fonts)
}

// pageFonts maps a page's font names to fonts.
func (d *document) pageFonts(page *object) map[string]*font {
	resources := d.dictOf(dictValue(page.dict, "Resources"))
	fontDict := d.dictOf(dictValue(resources, "Font"))
	fonts := map[string]*font{}
	for _, match := range namedRef.FindAllStringSubmatch(fontDict, -1) {
		number, _ := strconv.Atoi(match[2])
		fonts[match[1]] = d.font(number)
	}
	return fonts
}

var namedRef = regexp.MustCompile(`/([^\s/<>\[\]()]+)\s+(\d+)\s+\d+\s+R`)

// font reads one font: whether its codes are two bytes, and its map to Unicode.
func (d *document) font(number int) *font {
	key := strconv.Itoa(number)
	if cached, ok := d.fonts[key]; ok {
		return cached
	}
	f := &font{width: 1}
	d.fonts[key] = f

	obj := d.objects[number]
	if obj == nil {
		return f
	}
	if d.name(obj.dict, "Subtype") == "Type0" {
		f.width = 2
	}
	if id := refs(dictValue(obj.dict, "ToUnicode")); len(id) > 0 {
		if data := d.decoded(d.objects[id[0]]); data != nil {
			f.toUnicode, f.width = parseCMap(data, f.width)
		}
	}
	// A simple font without a text map may still name its glyphs, which is text enough.
	if f.width == 1 {
		encoding := d.dictOf(dictValue(obj.dict, "Encoding"))
		if strings.HasPrefix(encoding, "<<") {
			array := dictValue(encoding, "Differences")
			if target := d.resolve(array); target != nil && !strings.HasPrefix(array, "[") {
				array = target.value
			}
			f.differences = readDifferences(array)
		}
	}
	return f
}

// dictOf answers a dictionary given inline or by reference.
func (d *document) dictOf(value string) string {
	if ids := refs(value); len(ids) == 1 && !strings.HasPrefix(strings.TrimSpace(value), "<<") {
		if obj := d.objects[ids[0]]; obj != nil {
			return obj.dict
		}
	}
	return value
}

func (d *document) resolve(value string) *object {
	if ids := refs(value); len(ids) > 0 {
		return d.objects[ids[0]]
	}
	return nil
}

// name reads a name entry of a dictionary, following a reference.
func (d *document) name(dict, key string) string {
	names := d.names(dict, key)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// names reads a name or an array of names, following a reference.
func (d *document) names(dict, key string) []string {
	value := dictValue(dict, key)
	if ids := refs(value); len(ids) == 1 && !strings.Contains(value, "/") {
		if obj := d.objects[ids[0]]; obj != nil {
			value = obj.value
		}
	}
	var out []string
	for _, match := range nameToken.FindAllStringSubmatch(value, -1) {
		out = append(out, match[1])
	}
	return out
}

var nameToken = regexp.MustCompile(`/([A-Za-z0-9]+)`)

// dictValue finds the value of a key in a dictionary's text: a nested dictionary, an array,
// a reference, a name, a number. It reads the outermost dictionary only.
func dictValue(dict, key string) string {
	depth := 0
	for i := 0; i < len(dict); i++ {
		switch {
		case strings.HasPrefix(dict[i:], "<<"):
			depth++
			i++
		case strings.HasPrefix(dict[i:], ">>"):
			depth--
			i++
		case dict[i] == '(':
			i = skipLiteral(dict, i)
		case dict[i] == '/' && depth == 1:
			end := i + 1
			for end < len(dict) && !isDelimiter(dict[end]) {
				end++
			}
			if dict[i+1:end] == key {
				return readValue(dict[end:])
			}
			i = end - 1
		}
	}
	return ""
}

// readValue reads the first value at the start of s.
func readValue(s string) string {
	s = strings.TrimLeft(s, " \t\r\n")
	switch {
	case strings.HasPrefix(s, "<<"):
		depth := 0
		for i := 0; i < len(s); i++ {
			switch {
			case strings.HasPrefix(s[i:], "<<"):
				depth++
				i++
			case strings.HasPrefix(s[i:], ">>"):
				depth--
				i++
				if depth == 0 {
					return s[:i+1]
				}
			case s[i] == '(':
				i = skipLiteral(s, i)
			}
		}
		return s
	case strings.HasPrefix(s, "["):
		depth := 0
		for i := 0; i < len(s); i++ {
			switch s[i] {
			case '[':
				depth++
			case ']':
				depth--
				if depth == 0 {
					return s[:i+1]
				}
			case '(':
				i = skipLiteral(s, i)
			}
		}
		return s
	case strings.HasPrefix(s, "/"):
		end := 1
		for end < len(s) && !isDelimiter(s[end]) {
			end++
		}
		return s[:end]
	default:
		if match := leadingRef.FindString(s); match != "" {
			return match
		}
		end := 0
		for end < len(s) && !isDelimiter(s[end]) {
			end++
		}
		return s[:end]
	}
}

var (
	leadingRef = regexp.MustCompile(`^\d+\s+\d+\s+R`)
	refPattern = regexp.MustCompile(`(\d+)\s+\d+\s+R`)
)

// refs reads the object numbers of the references in a value.
func refs(value string) []int {
	var out []int
	for _, match := range refPattern.FindAllStringSubmatch(value, -1) {
		if number, err := strconv.Atoi(match[1]); err == nil {
			out = append(out, number)
		}
	}
	return out
}

func directInt(dict, key string) (int, bool) {
	value := dictValue(dict, key)
	if value == "" || refPattern.MatchString(value) {
		return 0, false
	}
	number, err := strconv.Atoi(value)
	return number, err == nil
}

func isDelimiter(b byte) bool {
	return strings.IndexByte(" \t\r\n\f\x00/<>[]()%", b) >= 0
}

// skipLiteral answers the index of the parenthesis that closes the literal string at i.
func skipLiteral(s string, i int) int {
	depth := 0
	for ; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(s) - 1
}

func hexBytes(s string) []byte {
	var clean strings.Builder
	for _, r := range s {
		if strings.ContainsRune("0123456789abcdefABCDEF", r) {
			clean.WriteRune(r)
		}
		if r == '>' {
			break
		}
	}
	digits := clean.String()
	if len(digits)%2 == 1 {
		digits += "0"
	}
	out := make([]byte, len(digits)/2)
	for i := range out {
		value, _ := strconv.ParseUint(digits[2*i:2*i+2], 16, 8)
		out[i] = byte(value)
	}
	return out
}

// font is what decoding a shown string needs.
type font struct {
	width     int
	toUnicode map[uint32]string
	// differences is what the font's /Encoding says one-byte codes draw, by glyph name;
	// an empty text is a glyph whose name says nothing.
	differences map[byte]string
	// shown counts the codes shown in this font, unmapped those of them that had no
	// known text: what tells a page of words from a page of glyph numbers.
	shown, unmapped int
}

// decode turns the bytes of a shown string into text.
func (f *font) decode(raw []byte) string {
	if f == nil {
		f = &font{width: 1}
	}
	var out strings.Builder
	if f.toUnicode == nil && f.width == 2 {
		// No map, two-byte codes: sometimes plain UTF-16, mostly glyph ids with no text.
		// It is written as UTF-16 but counted as unmapped, so a page made of it is not
		// taken for text.
		for i := 0; i+1 < len(raw); i += 2 {
			f.shown++
			f.unmapped++
			r := rune(raw[i])<<8 | rune(raw[i+1])
			if r >= 0x20 {
				out.WriteRune(r)
			}
		}
		return out.String()
	}

	for i := 0; i < len(raw); {
		width := min(f.width, len(raw)-i)
		code := uint32(0)
		for _, b := range raw[i : i+width] {
			code = code<<8 | uint32(b)
		}
		i += width
		f.shown++

		if text, ok := f.toUnicode[code]; ok {
			out.WriteString(text)
			continue
		}
		if f.width != 1 {
			f.unmapped++
			continue
		}
		if text, ok := f.differences[byte(code)]; ok {
			if text == "" {
				f.unmapped++
			}
			out.WriteString(text)
			continue
		}
		// A control code in a simple font is a glyph number, not a character.
		if code < 0x20 {
			f.unmapped++
			continue
		}
		out.WriteRune(winAnsi(byte(code)))
	}
	return out.String()
}

// readDifferences reads a /Differences array: a code, then the names of the glyphs drawn
// by it and the codes after it, then the next code. [65 /A /B 97 /a] maps 65, 66 and 97.
func readDifferences(array string) map[byte]string {
	out := map[byte]string{}
	code := -1
	for i := 0; i < len(array); {
		switch c := array[i]; {
		case c >= '0' && c <= '9':
			end := i
			for end < len(array) && array[end] >= '0' && array[end] <= '9' {
				end++
			}
			code, _ = strconv.Atoi(array[i:end])
			i = end
		case c == '/':
			end := i + 1
			for end < len(array) && !isDelimiter(array[end]) {
				end++
			}
			if code >= 0 && code <= 0xFF {
				text, _ := glyphText(array[i+1 : end])
				out[byte(code)] = text
				code++
			}
			i = end
		default:
			i++
		}
	}
	return out
}

// winAnsi maps a byte of the standard Western encoding to its character.
func winAnsi(b byte) rune {
	if b >= 0x80 && b <= 0x9f {
		if r := cp1252[b-0x80]; r != 0 {
			return r
		}
	}
	return rune(b)
}

var cp1252 = [32]rune{
	0x20AC, 0, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, 0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0, 0x017D, 0,
	0, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, 0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0, 0x017E, 0x0178,
}

var (
	bfcharBlock  = regexp.MustCompile(`(?s)beginbfchar(.*?)endbfchar`)
	bfrangeBlock = regexp.MustCompile(`(?s)beginbfrange(.*?)endbfrange`)
	codespace    = regexp.MustCompile(`(?s)begincodespacerange\s*<([0-9A-Fa-f]+)>`)
	hexToken     = regexp.MustCompile(`<([0-9A-Fa-f\s]*)>|\[|\]`)
)

// parseCMap reads a ToUnicode map: single codes (bfchar) and ranges (bfrange), and how
// many bytes a code has.
func parseCMap(data []byte, width int) (map[uint32]string, int) {
	text := string(data)
	if match := codespace.FindStringSubmatch(text); match != nil {
		width = max(1, len(match[1])/2)
	}
	out := map[uint32]string{}

	for _, block := range bfcharBlock.FindAllStringSubmatch(text, -1) {
		tokens := hexToken.FindAllStringSubmatch(block[1], -1)
		for i := 0; i+1 < len(tokens); i += 2 {
			out[codeOf(tokens[i][1])] = utf16Text(tokens[i+1][1])
		}
	}

	for _, block := range bfrangeBlock.FindAllStringSubmatch(text, -1) {
		tokens := hexToken.FindAllStringSubmatch(block[1], -1)
		for i := 0; i+2 < len(tokens); {
			low, high := codeOf(tokens[i][1]), codeOf(tokens[i+1][1])
			if high < low || high-low > 0xFFFF {
				i += 3
				continue
			}
			if tokens[i+2][0] == "[" {
				j := i + 3
				for code := low; j < len(tokens) && tokens[j][0] != "]"; j, code = j+1, code+1 {
					out[code] = utf16Text(tokens[j][1])
				}
				i = j + 1
				continue
			}
			base := []rune(utf16Text(tokens[i+2][1]))
			for code := low; code <= high && len(base) > 0; code++ {
				shifted := append([]rune(nil), base...)
				shifted[len(shifted)-1] += rune(code - low)
				out[code] = string(shifted)
			}
			i += 3
		}
	}
	return out, width
}

func codeOf(hex string) uint32 {
	value, _ := strconv.ParseUint(strings.Join(strings.Fields(hex), ""), 16, 32)
	return uint32(value)
}

// utf16Text reads the big-endian UTF-16 a CMap gives its text in.
func utf16Text(hex string) string {
	raw := hexBytes(hex)
	units := make([]uint16, 0, len(raw)/2)
	for i := 0; i+1 < len(raw); i += 2 {
		units = append(units, uint16(raw[i])<<8|uint16(raw[i+1]))
	}
	if len(raw)%2 == 1 {
		units = append(units, uint16(raw[len(raw)-1]))
	}
	return string(utf16.Decode(units))
}

// render runs a content stream and collects what it shows.
func render(content []byte, fonts map[string]*font) string {
	lexer := &lexer{data: content}
	var out strings.Builder
	var operands []token
	var current *font
	lastY, haveY := 0.0, false

	newline := func() {
		if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
			out.WriteByte('\n')
		}
	}
	space := func() {
		if s := out.String(); out.Len() > 0 && !strings.HasSuffix(s, " ") && !strings.HasSuffix(s, "\n") {
			out.WriteByte(' ')
		}
	}
	show := func(t token) {
		if t.kind == tokenString {
			out.WriteString(current.decode(t.bytes))
		}
	}

	for {
		t, ok := lexer.next()
		if !ok {
			break
		}
		if t.kind != tokenOperator {
			operands = append(operands, t)
			continue
		}

		switch t.text {
		case "Tf":
			if len(operands) >= 2 && operands[len(operands)-2].kind == tokenName {
				current = fonts[operands[len(operands)-2].text]
			}
		case "Tj":
			if len(operands) > 0 {
				show(operands[len(operands)-1])
			}
		case "'", "\"":
			newline()
			if len(operands) > 0 {
				show(operands[len(operands)-1])
			}
		case "TJ":
			for _, item := range lexer.lastArray {
				switch item.kind {
				case tokenString:
					show(item)
				case tokenNumber:
					// A wide gap between strings is a space between words.
					if item.number < -200 {
						space()
					}
				}
			}
		case "T*":
			newline()
		case "Td", "TD":
			if len(operands) >= 2 {
				ty := operands[len(operands)-1].number
				tx := operands[len(operands)-2].number
				switch {
				case ty != 0:
					newline()
				case tx > 0:
					space()
				}
			}
		case "Tm":
			if len(operands) >= 6 {
				y := operands[len(operands)-1].number
				if haveY && y != lastY {
					newline()
				} else if haveY {
					space()
				}
				lastY, haveY = y, true
			}
		case "ET":
			space()
		case "BT":
			haveY = false
		}
		operands = operands[:0]
		lexer.lastArray = nil
	}

	return strings.TrimSpace(collapse(out.String()))
}

// collapse drops runs of blank lines and spaces at line ends.
func collapse(text string) string {
	lines := strings.Split(text, "\n")
	out := lines[:0]
	for _, line := range lines {
		line = strings.TrimRight(line, " ")
		if line == "" && len(out) > 0 && out[len(out)-1] == "" {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

type tokenKind int

const (
	tokenNumber tokenKind = iota
	tokenString
	tokenName
	tokenOperator
	tokenOther
)

type token struct {
	kind   tokenKind
	text   string
	bytes  []byte
	number float64
}

// lexer reads the tokens of a content stream. An array is read whole and kept for the
// operator that follows it, which is how TJ gets its strings and gaps.
type lexer struct {
	data      []byte
	at        int
	lastArray []token
}

func (l *lexer) next() (token, bool) {
	for {
		l.skipSpace()
		if l.at >= len(l.data) {
			return token{}, false
		}
		c := l.data[l.at]
		switch {
		case c == '%':
			for l.at < len(l.data) && l.data[l.at] != '\n' && l.data[l.at] != '\r' {
				l.at++
			}
		case c == '(':
			return token{kind: tokenString, bytes: l.literal()}, true
		case c == '<' && l.at+1 < len(l.data) && l.data[l.at+1] == '<':
			l.skipDict()
			return token{kind: tokenOther}, true
		case c == '<':
			end := bytes.IndexByte(l.data[l.at:], '>')
			if end < 0 {
				end = len(l.data) - l.at - 1
			}
			raw := string(l.data[l.at+1 : l.at+end])
			l.at += end + 1
			return token{kind: tokenString, bytes: hexBytes(raw)}, true
		case c == '[':
			l.at++
			var items []token
			for {
				l.skipSpace()
				if l.at >= len(l.data) || l.data[l.at] == ']' {
					l.at++
					break
				}
				item, ok := l.next()
				if !ok {
					break
				}
				items = append(items, item)
			}
			l.lastArray = items
			return token{kind: tokenOther}, true
		case c == ']' || c == '>' || c == ')' || c == '{' || c == '}':
			l.at++
		case c == '/':
			start := l.at + 1
			l.at++
			for l.at < len(l.data) && !isDelimiter(l.data[l.at]) {
				l.at++
			}
			return token{kind: tokenName, text: string(l.data[start:l.at])}, true
		default:
			start := l.at
			for l.at < len(l.data) && !isDelimiter(l.data[l.at]) {
				l.at++
			}
			word := string(l.data[start:l.at])
			if word == "" {
				l.at++
				continue
			}
			if number, err := strconv.ParseFloat(word, 64); err == nil {
				return token{kind: tokenNumber, number: number, text: word}, true
			}
			if word == "BI" {
				l.skipInlineImage()
				continue
			}
			return token{kind: tokenOperator, text: word}, true
		}
	}
}

func (l *lexer) skipSpace() {
	for l.at < len(l.data) && strings.IndexByte(" \t\r\n\f\x00", l.data[l.at]) >= 0 {
		l.at++
	}
}

func (l *lexer) skipDict() {
	depth := 0
	for l.at < len(l.data) {
		switch {
		case bytes.HasPrefix(l.data[l.at:], []byte("<<")):
			depth++
			l.at += 2
		case bytes.HasPrefix(l.data[l.at:], []byte(">>")):
			depth--
			l.at += 2
			if depth == 0 {
				return
			}
		case l.data[l.at] == '(':
			l.literal()
		default:
			l.at++
		}
	}
}

// skipInlineImage passes over the binary data of an inline image, up to its EI.
func (l *lexer) skipInlineImage() {
	if end := bytes.Index(l.data[l.at:], []byte(" ID")); end >= 0 {
		l.at += end + 3
	}
	for l.at+2 < len(l.data) {
		if l.data[l.at] == 'E' && l.data[l.at+1] == 'I' && isDelimiter(l.data[l.at+2]) && isDelimiter(l.data[l.at-1]) {
			l.at += 2
			return
		}
		l.at++
	}
	l.at = len(l.data)
}

// literal reads a literal string with its escapes and nested parentheses.
func (l *lexer) literal() []byte {
	l.at++
	var out []byte
	depth := 1
	for l.at < len(l.data) {
		c := l.data[l.at]
		l.at++
		switch c {
		case '\\':
			if l.at >= len(l.data) {
				return out
			}
			e := l.data[l.at]
			l.at++
			switch e {
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case '\r':
				if l.at < len(l.data) && l.data[l.at] == '\n' {
					l.at++
				}
			case '\n':
			default:
				if e >= '0' && e <= '7' {
					value := int(e - '0')
					for k := 0; k < 2 && l.at < len(l.data) && l.data[l.at] >= '0' && l.data[l.at] <= '7'; k++ {
						value = value*8 + int(l.data[l.at]-'0')
						l.at++
					}
					out = append(out, byte(value))
				} else {
					out = append(out, e)
				}
			}
		case '(':
			depth++
			out = append(out, c)
		case ')':
			depth--
			if depth == 0 {
				return out
			}
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return out
}

// Summary says in words what was pulled out, for the caller to read before the text.
func (r Result) Summary() string {
	if r.Unreadable {
		return UnreadableNote
	}
	if strings.TrimSpace(r.Text) == "" {
		return fmt.Sprintf("no extractable text in %d pages (a scan, or fonts without a text map)", r.Pages)
	}
	summary := fmt.Sprintf("text extracted, %d pages", r.Pages)
	if r.Truncated {
		summary += ", cut at the size cap"
	}
	return summary
}
