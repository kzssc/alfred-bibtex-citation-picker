package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Citing BookOrbit books like BibTeX entries.
//
// Each book result gets a readable citekey, "Author Year Title" with
// underscores (León_2024_The_Map_in_the_Machine); books already in Zotero
// (same Better BibTeX key in the library) cite the Zotero entry instead.
// The citation actions work as for BibTeX entries; the first time a book is
// cited, its BibTeX entry is appended to the BookOrbit bibliography
// (`bookorbit_bib_path`, default: BookOrbit.bib next to the main library), so
// Pandoc/LaTeX and the formatted-reference actions can resolve the key.
// Reading notes for books are named "Author Year Title.md".

func expandHome(p string) string {
	p = strings.TrimSpace(p)
	if strings.HasPrefix(p, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

func boBibPath() string {
	if p := expandHome(os.Getenv("bookorbit_bib_path")); p != "" {
		return p
	}
	if lib := expandHome(os.Getenv("bibtex_library_path")); lib != "" {
		return filepath.Join(filepath.Dir(lib), "BookOrbit.bib")
	}
	return filepath.Join(filepath.Dir(boTokenPath()), "BookOrbit.bib")
}

// ---------------------------------------------------------------------------
// Names

var boParticles = map[string]bool{"van": true, "von": true, "de": true, "der": true, "den": true, "da": true,
	"di": true, "du": true, "del": true, "della": true, "des": true, "dos": true, "das": true, "la": true,
	"le": true, "ten": true, "ter": true, "zu": true, "af": true, "al": true, "bin": true, "ibn": true}
var boSuffixes = map[string]bool{"jr": true, "jr.": true, "sr": true, "sr.": true, "ii": true, "iii": true, "iv": true}

// "Martin Luther King Jr." -> family "King", given "Martin Luther", suffix "Jr."
func boSplitName(name string) (family, given, suffix string) {
	name = strings.TrimSpace(name)
	if i := strings.Index(name, ","); i != -1 { // already "Family, Given"
		return strings.TrimSpace(name[:i]), strings.TrimSpace(name[i+1:]), ""
	}
	words := strings.Fields(name)
	if len(words) > 1 && boSuffixes[strings.ToLower(words[len(words)-1])] {
		suffix = words[len(words)-1]
		words = words[:len(words)-1]
	}
	if len(words) <= 1 {
		return strings.Join(words, " "), "", suffix
	}
	start := len(words) - 1
	for start > 1 && boParticles[strings.ToLower(words[start-1])] {
		start--
	}
	return strings.Join(words[start:], " "), strings.Join(words[:start], " "), suffix
}

func boBibtexName(name string) string {
	family, given, suffix := boSplitName(name)
	switch {
	case given == "":
		return "{" + family + "}" // single-word or corporate name
	case suffix != "":
		return family + ", " + suffix + ", " + given
	default:
		return family + ", " + given
	}
}

// ---------------------------------------------------------------------------
// Citekey

var boSkipWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a ab aboard about above across after against al along amid among an and
		anti around as at before behind below beneath beside besides between beyond but by d da das de del dell
		dello dei degli della delle dem den der des despite die do down du during ein eine einem einen einer
		eines el en et except for from gli i il in inside into is l la las le les like lo los near nor of off on
		onto or over past per plus round save since so some sur than the through to toward towards un una unas
		under underneath une unlike uno unos until up upon versus via von while with within without yet zu zum`) {
		boSkipWords[w] = true
	}
}

var boIntraWordPunct = strings.NewReplacer("'", "", "’", "", "‘", "", "-", "", "‐", "", "‑", "")

func boKeyWords(s string) []string {
	s = boIntraWordPunct.Replace(foldDiacritics(s))
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func boYear(item map[string]any) string {
	if y := num(item["publishedYear"]); y > 0 {
		return strconv.Itoa(y)
	}
	return ""
}

func boFullTitle(item map[string]any) string {
	title := strings.TrimSpace(str(item["title"]))
	if sub := strings.TrimSpace(str(item["subtitle"])); sub != "" {
		title += ": " + sub
	}
	return title
}

// Better BibTeX key, only used to recognise books that are already in Zotero
func boBBTKey(item map[string]any) string {
	var key strings.Builder
	if authors := strList(item["authors"]); len(authors) > 0 {
		family, _, _ := boSplitName(authors[0])
		key.WriteString(strings.ToLower(strings.Join(boKeyWords(family), "")))
	}
	key.WriteString(boYear(item))
	n := 0
	for _, w := range boKeyWords(boFullTitle(item)) {
		if n == 3 {
			break
		}
		if boSkipWords[strings.ToLower(w)] {
			continue
		}
		r := []rune(w)
		key.WriteString(strings.ToUpper(string(r[0])) + string(r[1:]))
		n++
	}
	if key.Len() == 0 {
		return "bookorbit" + fmt.Sprint(item["id"])
	}
	return key.String()
}

// Readable key: the reading-note name with underscores for spaces, e.g.
// León_2024_The_Map_in_the_Machine (Pandoc and BibTeX reject spaces in keys,
// even in @{…}).
var boKeyUnsafe = regexp.MustCompile(`[^\p{L}\p{N}\s-]+`)

func boCitekeyBase(item map[string]any) string {
	name := strings.ReplaceAll(boNoteTitle(item), " & ", " and ")
	name = strings.NewReplacer("'", "", "’", "", "‘", "").Replace(name)
	key := strings.Join(strings.Fields(boKeyUnsafe.ReplaceAllString(name, " ")), "_")
	if key == "" {
		return "bookorbit_" + fmt.Sprint(item["id"])
	}
	return key
}

func boEntryIDPattern(id string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^@\w+\{([^,\s]+),[^@]*?\n\s*bookorbit\s*=\s*\{` + regexp.QuoteMeta(id) + `\}`)
}

// key of the book in BookOrbit.bib, if it was cited before
func boExistingKey(boBib []byte, id string) string {
	if m := boEntryIDPattern(id).FindSubmatch(boBib); m != nil {
		return string(m[1])
	}
	return ""
}

type boLibraries struct{ boBib, mainBib, secondBib []byte }

func loadBoLibraries() boLibraries {
	read := func(p string) []byte {
		if p = expandHome(p); p == "" {
			return nil
		}
		data, _ := os.ReadFile(p)
		return data
	}
	return boLibraries{read(boBibPath()), read(os.Getenv("bibtex_library_path")), read(os.Getenv("secondary_library_path"))}
}

func (l boLibraries) keyTaken(key string) bool {
	needle := []byte("{" + key + ",")
	for _, data := range [][]byte{l.boBib, l.mainBib, l.secondBib} {
		if bytes.Contains(data, needle) {
			return true
		}
	}
	return false
}

func (l boLibraries) inMainLibraries(key string) bool {
	needle := []byte("{" + key + ",")
	return bytes.Contains(l.mainBib, needle) || bytes.Contains(l.secondBib, needle)
}

// The book's citekey, and whether it is an existing entry of the BibTeX
// library (the same Better BibTeX key means the same author, year and title:
// the book is already in Zotero, so cite that entry rather than a duplicate).
func boCitekey(item map[string]any, libs boLibraries) (key string, inLibrary bool) {
	id := fmt.Sprint(item["id"])
	if key := boExistingKey(libs.boBib, id); key != "" {
		return key, false
	}
	if bbt := boBBTKey(item); libs.inMainLibraries(bbt) {
		return bbt, true
	}
	base := boCitekeyBase(item)
	key = base
	// another book with the same author, year and title: key_b, key_c, …
	for i := 1; libs.keyTaken(key) && i < 26; i++ {
		key = base + "_" + string(rune('a'+i))
	}
	return key, false
}

// ---------------------------------------------------------------------------
// BibTeX entry

var boBibtexEscaper = strings.NewReplacer(`\`, `\textbackslash{}`, "{", `\{`, "}", `\}`,
	"&", `\&`, "%", `\%`, "$", `\$`, "#", `\#`, "_", `\_`)

var boOrdinals = map[string]string{"first": "1", "second": "2", "third": "3", "fourth": "4", "fifth": "5",
	"sixth": "6", "seventh": "7", "eighth": "8", "ninth": "9", "tenth": "10"}
var boEditionNum = regexp.MustCompile(`(?i)\b(\d+)(?:st|nd|rd|th)?\b`)
var boEditionWord = regexp.MustCompile(`(?i)\s*\b(edition|ed\.?)\s*$`)

func boEdition(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	ed := ""
	if m := boEditionNum.FindStringSubmatch(raw); m != nil {
		ed = m[1]
	} else {
		for word, n := range boOrdinals {
			if strings.Contains(strings.ToLower(raw), word) {
				ed = n
				break
			}
		}
	}
	if ed == "" {
		return boEditionWord.ReplaceAllString(raw, "") // e.g. "Revised"
	}
	if ed == "1" {
		return ""
	}
	return ed
}

func boBibtex(item map[string]any, key string) string {
	var fields [][2]string
	add := func(name, value string) {
		if value = strings.TrimSpace(value); value != "" {
			fields = append(fields, [2]string{name, value})
		}
	}
	add("title", boBibtexEscaper.Replace(boFullTitle(item)))
	if sub := str(item["subtitle"]); sub != "" {
		add("shorttitle", boBibtexEscaper.Replace(str(item["title"])))
	}
	var names []string
	for _, a := range strList(item["authors"]) {
		names = append(names, boBibtexName(boBibtexEscaper.Replace(a)))
	}
	add("author", strings.Join(names, " and "))
	add("year", boYear(item))
	add("publisher", boBibtexEscaper.Replace(str(item["publisher"])))
	add("edition", boBibtexEscaper.Replace(boEdition(str(item["editionName"]))))
	if series := str(item["seriesName"]); series != "" {
		add("series", boBibtexEscaper.Replace(series))
		if idx := item["seriesIndex"]; idx != nil {
			add("number", strings.TrimSuffix(fmt.Sprint(idx), ".0"))
		}
	}
	isbn := str(item["isbn13"])
	if isbn == "" {
		isbn = str(item["isbn10"])
	}
	add("isbn", isbn)
	if lang := str(item["language"]); lang != "" {
		add("langid", strings.ToLower(lang))
	}
	add("bookorbit", fmt.Sprint(item["id"])) // ignored by citeproc; marks the book for reuse

	var b strings.Builder
	b.WriteString("@book{" + key + ",\n")
	for i, f := range fields {
		b.WriteString("  " + f[0] + " = {" + f[1] + "}")
		if i < len(fields)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("}\n")
	return b.String()
}

// `bookorbit-ensure <citekey>`: before a citation action, append the book's
// entry to BookOrbit.bib unless it is there. Prints the citekey unchanged, so
// the node is transparent for BibTeX entries (and for variables left over from
// an earlier BookOrbit item when chaining citations).
func boEnsureEntry(citekey string) {
	defer fmt.Print(citekey)
	entry := os.Getenv("bookorbit_bibtex")
	if citekey == "" || entry == "" || os.Getenv("bookorbit_citekey") != citekey {
		return
	}
	path := boBibPath()
	data, _ := os.ReadFile(path)
	if boExistingKey(data, os.Getenv("bookorbit_id")) != "" || bytes.Contains(data, []byte("{"+citekey+",")) {
		return
	}
	os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot write BookOrbit bibliography:", err)
		return
	}
	defer f.Close()
	prefix := ""
	if len(data) > 0 {
		prefix = "\n"
		if !bytes.HasSuffix(data, []byte("\n")) {
			prefix = "\n\n"
		}
	}
	f.WriteString(prefix + entry)
}

// ---------------------------------------------------------------------------
// Reading notes: "Author Year Title.md"

var boFilenameUnsafe = regexp.MustCompile(`[/\\:*?"<>|#^\[\]]+`)

func boNoteTitle(item map[string]any) string {
	var parts []string
	authors := strList(item["authors"])
	families := make([]string, len(authors))
	for i, a := range authors {
		families[i], _, _ = boSplitName(a)
	}
	switch {
	case len(families) == 1:
		parts = append(parts, families[0])
	case len(families) == 2:
		parts = append(parts, families[0]+" & "+families[1])
	case len(families) > 2:
		parts = append(parts, families[0]+" et al.")
	}
	if y := boYear(item); y != "" {
		parts = append(parts, y)
	}
	title := str(item["title"])
	if title == "" {
		title = "Untitled"
	}
	parts = append(parts, title)
	name := boFilenameUnsafe.ReplaceAllString(strings.Join(parts, " "), " ")
	name = strings.Join(strings.Fields(name), " ")
	if r := []rune(name); len(r) > 200 {
		name = string(r[:200])
	}
	return strings.TrimRight(name, ". ")
}

func yamlQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func boNoteFrontmatter(item map[string]any, citekey, link string) string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("title: " + yamlQuote(boFullTitle(item)) + "\n")
	if authors := strList(item["authors"]); len(authors) > 0 {
		b.WriteString("author:\n")
		for _, a := range authors {
			b.WriteString("  - " + yamlQuote(a) + "\n")
		}
	}
	if y := boYear(item); y != "" {
		b.WriteString("year: " + y + "\n")
	}
	b.WriteString("citekey: " + citekey + "\n")
	b.WriteString("bookorbit: " + link + "\n")
	b.WriteString("tags: \naliases:\n---\n\n")
	return b.String()
}

func litNoteFolderPath() string { return expandHome(os.Getenv("literature_note_folder")) }

func boNoteExists(noteTitle string) bool {
	folder := litNoteFolderPath()
	return folder != "" && fileExists(filepath.Join(folder, noteTitle+".md"))
}
