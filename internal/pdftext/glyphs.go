package pdftext

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// A simple font without a ToUnicode map may still say which glyph each code draws, by name,
// in the /Differences of its /Encoding: [65 /Acyrillic /Becyrillic ...]. The names are
// those of the Adobe Glyph List; this file knows the part of it that Serbian (Latin and
// Cyrillic), Russian and Western texts need, and the uniXXXX and uXXXX names that spell a
// character out. A name it does not know draws a glyph with no known text.

// glyphText answers the text a glyph name stands for, and whether it is known.
func glyphText(name string) (string, bool) {
	// A suffix after a dot is a variant of the same glyph: a.sc, one.oldstyle.
	if dot := strings.IndexByte(name, '.'); dot > 0 {
		name = name[:dot]
	}
	// Underscores join the parts of a ligature: f_f_i.
	if strings.Contains(name, "_") {
		var out strings.Builder
		for _, part := range strings.Split(name, "_") {
			text, ok := glyphText(part)
			if !ok {
				return "", false
			}
			out.WriteString(text)
		}
		return out.String(), true
	}

	if r, ok := glyphs[name]; ok {
		return string(r), true
	}
	if len(name) == 1 && isASCIILetter(name[0]) {
		return name, true
	}
	if r, ok := spelled(name); ok {
		return string(r), true
	}
	return "", false
}

// spelled reads the names that give the code point itself: uni0416, u1F600.
func spelled(name string) (rune, bool) {
	var hex string
	switch {
	case strings.HasPrefix(name, "uni") && len(name) == 7:
		hex = name[3:]
	case strings.HasPrefix(name, "u") && len(name) >= 5 && len(name) <= 7:
		hex = name[1:]
	default:
		return 0, false
	}
	value, err := strconv.ParseUint(hex, 16, 32)
	if err != nil || !utf8.ValidRune(rune(value)) {
		return 0, false
	}
	return rune(value), true
}

func isASCIILetter(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z'
}

// glyphs maps glyph names to characters.
var glyphs = map[string]rune{}

func init() {
	// Each run names consecutive code points from its first one.
	runs := []struct {
		first rune
		names string
	}{
		{0x20, "space exclam quotedbl numbersign dollar percent ampersand quotesingle parenleft parenright " +
			"asterisk plus comma hyphen period slash zero one two three four five six seven eight nine colon " +
			"semicolon less equal greater question at"},
		{0x5B, "bracketleft backslash bracketright asciicircum underscore grave"},
		{0x7B, "braceleft bar braceright asciitilde"},
		{0xA0, "nbspace exclamdown cent sterling currency yen brokenbar section dieresis copyright ordfeminine " +
			"guillemotleft logicalnot sfthyphen registered macron degree plusminus twosuperior threesuperior acute " +
			"mu paragraph periodcentered cedilla onesuperior ordmasculine guillemotright onequarter onehalf " +
			"threequarters questiondown Agrave Aacute Acircumflex Atilde Adieresis Aring AE Ccedilla Egrave Eacute " +
			"Ecircumflex Edieresis Igrave Iacute Icircumflex Idieresis Eth Ntilde Ograve Oacute Ocircumflex Otilde " +
			"Odieresis multiply Oslash Ugrave Uacute Ucircumflex Udieresis Yacute Thorn germandbls agrave aacute " +
			"acircumflex atilde adieresis aring ae ccedilla egrave eacute ecircumflex edieresis igrave iacute " +
			"icircumflex idieresis eth ntilde ograve oacute ocircumflex otilde odieresis divide oslash ugrave " +
			"uacute ucircumflex udieresis yacute thorn ydieresis"},
		// Latin Extended-A: č, ć, đ, š, ž of Serbian Latin among them.
		{0x100, "Amacron amacron Abreve abreve Aogonek aogonek Cacute cacute Ccircumflex ccircumflex Cdotaccent " +
			"cdotaccent Ccaron ccaron Dcaron dcaron Dcroat dcroat Emacron emacron Ebreve ebreve Edotaccent " +
			"edotaccent Eogonek eogonek Ecaron ecaron Gcircumflex gcircumflex Gbreve gbreve Gdotaccent gdotaccent " +
			"Gcommaaccent gcommaaccent Hcircumflex hcircumflex Hbar hbar Itilde itilde Imacron imacron Ibreve " +
			"ibreve Iogonek iogonek Idotaccent dotlessi IJ ij Jcircumflex jcircumflex Kcommaaccent kcommaaccent " +
			"kgreenlandic Lacute lacute Lcommaaccent lcommaaccent Lcaron lcaron Ldot ldot Lslash lslash Nacute " +
			"nacute Ncommaaccent ncommaaccent Ncaron ncaron napostrophe Eng eng Omacron omacron Obreve obreve " +
			"Ohungarumlaut ohungarumlaut OE oe Racute racute Rcommaaccent rcommaaccent Rcaron rcaron Sacute sacute " +
			"Scircumflex scircumflex Scedilla scedilla Scaron scaron Tcommaaccent tcommaaccent Tcaron tcaron Tbar " +
			"tbar Utilde utilde Umacron umacron Ubreve ubreve Uring uring Uhungarumlaut uhungarumlaut Uogonek " +
			"uogonek Wcircumflex wcircumflex Ycircumflex ycircumflex Ydieresis Zacute zacute Zdotaccent zdotaccent " +
			"Zcaron zcaron longs"},
		// Cyrillic, in the newer names: Ё to Џ (with the Serbian letters), А to я, ё to џ.
		{0x401, "Iocyrillic Djecyrillic Gjecyrillic Ecyrillic Dzecyrillic Icyrillic Yicyrillic Jecyrillic " +
			"Ljecyrillic Njecyrillic Tshecyrillic Kjecyrillic"},
		{0x40E, "Ushortcyrillic Dzhecyrillic Acyrillic Becyrillic Vecyrillic Gecyrillic Decyrillic Iecyrillic " +
			"Zhecyrillic Zecyrillic Iicyrillic Iishortcyrillic Kacyrillic Elcyrillic Emcyrillic Encyrillic Ocyrillic " +
			"Pecyrillic Ercyrillic Escyrillic Tecyrillic Ucyrillic Efcyrillic Khacyrillic Tsecyrillic Checyrillic " +
			"Shacyrillic Shchacyrillic Hardsigncyrillic Yericyrillic Softsigncyrillic Ereversedcyrillic IUcyrillic " +
			"IAcyrillic acyrillic becyrillic vecyrillic gecyrillic decyrillic iecyrillic zhecyrillic zecyrillic " +
			"iicyrillic iishortcyrillic kacyrillic elcyrillic emcyrillic encyrillic ocyrillic pecyrillic ercyrillic " +
			"escyrillic tecyrillic ucyrillic efcyrillic khacyrillic tsecyrillic checyrillic shacyrillic " +
			"shchacyrillic hardsigncyrillic yericyrillic softsigncyrillic ereversedcyrillic iucyrillic iacyrillic"},
		{0x451, "iocyrillic djecyrillic gjecyrillic ecyrillic dzecyrillic icyrillic yicyrillic jecyrillic " +
			"ljecyrillic njecyrillic tshecyrillic kjecyrillic"},
		{0x45E, "ushortcyrillic dzhecyrillic"},
		// Cyrillic, in the older afii names most fonts still carry: Ё to Џ, А to я, ё to џ.
		{0x401, "afii10023 afii10051 afii10052 afii10053 afii10054 afii10055 afii10056 afii10057 afii10058 " +
			"afii10059 afii10060 afii10061"},
		{0x40E, "afii10062 afii10145"},
		{0x410, "afii10017 afii10018 afii10019 afii10020 afii10021 afii10022 afii10024 afii10025 afii10026 " +
			"afii10027 afii10028 afii10029 afii10030 afii10031 afii10032 afii10033 afii10034 afii10035 afii10036 " +
			"afii10037 afii10038 afii10039 afii10040 afii10041 afii10042 afii10043 afii10044 afii10045 afii10046 " +
			"afii10047 afii10048 afii10049 afii10065 afii10066 afii10067 afii10068 afii10069 afii10070 afii10072 " +
			"afii10073 afii10074 afii10075 afii10076 afii10077 afii10078 afii10079 afii10080 afii10081 afii10082 " +
			"afii10083 afii10084 afii10085 afii10086 afii10087 afii10088 afii10089 afii10090 afii10091 afii10092 " +
			"afii10093 afii10094 afii10095 afii10096 afii10097"},
		{0x451, "afii10071 afii10099 afii10100 afii10101 afii10102 afii10103 afii10104 afii10105 afii10106 " +
			"afii10107 afii10108 afii10109"},
		{0x45E, "afii10110 afii10193"},
	}
	for _, run := range runs {
		for i, name := range strings.Fields(run.names) {
			glyphs[name] = run.first + rune(i)
		}
	}

	for name, r := range map[string]rune{
		"Dslash": 0x110, "dmacron": 0x111, "Gcedilla": 0x122, "gcedilla": 0x123, "Kcedilla": 0x136,
		"kcedilla": 0x137, "Lcedilla": 0x13B, "lcedilla": 0x13C, "Ncedilla": 0x145, "ncedilla": 0x146,
		"Rcedilla": 0x156, "rcedilla": 0x157, "Tcedilla": 0x162, "tcedilla": 0x163, "Idot": 0x130,
		"Scommaaccent": 0x218, "scommaaccent": 0x219,
		"florin": 0x192, "circumflex": 0x2C6, "caron": 0x2C7, "breve": 0x2D8, "dotaccent": 0x2D9,
		"ring": 0x2DA, "ogonek": 0x2DB, "tilde": 0x2DC, "hungarumlaut": 0x2DD,
		"endash": 0x2013, "emdash": 0x2014, "quoteleft": 0x2018, "quoteright": 0x2019,
		"quotesinglbase": 0x201A, "quotedblleft": 0x201C, "quotedblright": 0x201D, "quotedblbase": 0x201E,
		"dagger": 0x2020, "daggerdbl": 0x2021, "bullet": 0x2022, "ellipsis": 0x2026, "perthousand": 0x2030,
		"guilsinglleft": 0x2039, "guilsinglright": 0x203A, "fraction": 0x2044, "Euro": 0x20AC,
		"afii61352": 0x2116, "numero": 0x2116, "trademark": 0x2122, "minus": 0x2212,
		"fi": 0xFB01, "fl": 0xFB02, "nonbreakingspace": 0xA0, "softhyphen": 0xAD,
		"middot": 0xB7, "mu1": 0xB5,
	} {
		glyphs[name] = r
	}
}
