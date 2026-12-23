package realuptimeerrors

// The named-value rule of errors-js/scrub.ts (scrubNamed): the value
// after a credential name is replaced, however the pair is written.
//
//	password=x  password="x"  password = 'x'      form text, source, SQL
//	{"password": "x"}  {\"password\": \"x\"}      JSON, and JSON inside JSON
//	{'api_key': 'x'}  {:token=>"x"}  [token] => x Python, Ruby, PHP
//	secret: x  API key: x  Authorization: Bearer x
//
// It is a scan by hand, not a regular expression: a name is looked for in a
// bounded stretch before each separator, a value is read forward once, and one
// left alone costs a bounded look, so the time is linear in the input.
//
// Where a value ends: a quoted one at its closing quote, or at the end of the
// text when that is missing; a bracketed one the same; an unquoted one at a
// space or one of bareStops, so what a password holds after a space, a comma or
// "#" stays; the one after an Authorization name at the end of its line or of
// the quotes around it, since no list of schemes is complete.
//
// Prose is the hard part: "token: hunter2x" and "token: expired" have one
// shape. Quoted values are data and always go. An unquoted value after a colon
// goes unless it is one of proseWords, or the name ends in one of messageTails
// ("TokenExpiredError: x"). The names that are also everyday words (auth,
// session, sig, signature, sid) lose an unquoted value only when it holds a
// digit, "+" or "=" and is not a port or a line number.

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	// A letter prefix (Python b'x', SQL N'x') or the backslashes of an escaped quote.
	quoteOpenRe = regexp.MustCompile("^(?:[bBuUrRfFnN]|[bB][rR]|[rR][bB]|(\\\\{1,7}))?[\"'`]")
	portRe      = regexp.MustCompile(`^[0-9]{1,5}(?:[^A-Za-z0-9]|$)`)
	schemeRe    = regexp.MustCompile(`^[A-Za-z0-9-]{1,20}[ \t]{1,32}`)
)

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(words) {
		set[w] = true
	}
	return set
}

var (
	// Credential names that are also everyday words.
	weakNames = wordSet("auth session sig signature sid")
	// A quoted value after a name that ends in one of these is a message.
	errorTails = wordSet("error errors exception")
	// And an unquoted value after a colon, for these.
	messageTails = wordSet("error errors exception exceptions warning failure failures failed expired invalid " +
		"missing required rejected denied revoked mismatch malformed unauthorized unsupported unknown disabled found")
	// Unquoted values that say something about a credential and are not one.
	proseWords = wordSet("null none nil undefined true false nan string number boolean bool str int bytes any object " +
		"expired invalid missing required empty blank malformed revoked rejected denied failed incorrect wrong " +
		"mismatch unexpected unauthorized unsupported unknown disabled optional not no is are was has have must " +
		"should cannot can could may the a an")
	schemes = wordSet("bearer basic negotiate ntlm token apikey jwt dpop")
	// Schemes with a parameter list: the value is the rest of the line.
	paramSchemes = wordSet("digest hawk oauth signature aws4-hmac-sha256")
)

// credentialIn says how a name holds a credential word: weak when all it has
// are weakNames, last when its last segment is part of one.
func credentialIn(segments []string) (weak, last bool) {
	weak = true
	for i := range segments {
		joined := ""
		for j := i; j < len(segments); j++ {
			joined += segments[j]
			if keyDenylist[joined] {
				weak = weak && weakNames[joined]
				last = last || j == len(segments)-1
			}
		}
	}
	return weak, last
}

func isWordByte(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || isDigit(c) || c == '_'
}

// quotedEnd reads a quoted value from its first content byte. The value was
// opened by `slashes` backslashes and the quote q: a quote inside it carries
// more of them. It returns where the content ends and where the text goes on,
// both size when nothing before it closes the value.
func quotedEnd(s string, i, size, slashes int, q byte) (int, int) {
	for run := 0; i < size; i++ {
		if s[i] == '\\' {
			run++
			continue
		}
		if s[i] == q {
			next := byte(0)
			if i+1 < size {
				next = s[i+1]
			}
			switch {
			case run < slashes: // the quote around the text this value is in
				return i - run, i - run
			case run%(2*slashes+2) != slashes: // escaped
			case isWordByte(next): // a quote the writer did not escape
			case slashes == 0 && next == q: // SQL doubles it
				i++
			default:
				return i - slashes, i + 1
			}
		}
		run = 0
	}
	return size, size
}

// quoteAt is the opening quote at i: where its content starts and how many
// backslashes it carries.
func quoteAt(s string, i int) (open, slashes int, ok bool) {
	q := quoteOpenRe.FindStringSubmatchIndex(s[i:])
	if q == nil {
		return 0, 0, false
	}
	if q[2] >= 0 {
		slashes = q[3] - q[2]
	}
	return i + q[1], slashes, true
}

// groupEnd reads a bracketed value from its opening bracket to past the one
// that closes it, quoted strings aside.
func groupEnd(s string, i int) int {
	depth, run := 0, 0
	for i < len(s) {
		switch s[i] {
		case '\\':
			run++
			i++
			continue
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
			if depth == 0 {
				return i + 1
			}
		case '"', '\'', '`':
			_, i = quotedEnd(s, i+1, len(s), run, s[i])
			run = 0
			continue
		}
		run = 0
		i++
	}
	return len(s)
}

// bareEnd reads an unquoted value: up to a delimiter or a space, brackets
// taken whole. trim leaves out what ends the text around the value: closing
// brackets it did not open, and the backslash of an escaped quote.
func bareEnd(s string, i int, trim bool) int {
	core := i
	for i < len(s) {
		switch c := s[i]; {
		case strings.IndexByte(bareStops, c) >= 0:
			return core
		case c == '(' || c == '[' || c == '{':
			i = groupEnd(s, i)
		case c < utf8.RuneSelf:
			if c == ' ' || c >= '\t' && c <= '\r' {
				return core
			}
			i++
			if trim && strings.IndexByte(")]}\\", c) >= 0 {
				continue
			}
		default:
			r, size := utf8.DecodeRuneInString(s[i:])
			if isJSSpace(r) {
				return core
			}
			i += size
		}
		core = i
	}
	return core
}

func isJSSpace(r rune) bool {
	return r == 0xa0 || r == 0x1680 || r >= 0x2000 && r <= 0x200a || r == 0x2028 || r == 0x2029 ||
		r == 0x202f || r == 0x205f || r == 0x3000 || r == 0xfeff
}

const bareStops = "&#;,\"'<>"

// proseAt says the unquoted value at i is one of proseWords. It reads a
// bounded number of bytes, as weakAt does, so a value left alone costs nothing.
func proseAt(s string, i int) bool {
	end := i
	for end < len(s) && end-i < 16 && isWordByte(s[end]) {
		end++
	}
	if !proseWords[strings.ToLower(s[i:end])] {
		return false
	}
	for n := 0; end < len(s) && n < 8 && strings.IndexByte(".!?:)]}", s[end]) >= 0; n++ {
		end++
	}
	return end == len(s) || s[end] <= ' ' || s[end] == '\\' || strings.IndexByte(bareStops, s[end]) >= 0
}

// weakAt says the unquoted value at i, after a name that is also an everyday
// word, looks like a credential.
func weakAt(s string, i int) bool {
	if strings.HasPrefix(s[i:], scrubbed) {
		return true
	}
	end, mark := i, false
	for end < len(s) && end-i < 64 && s[end] > ' ' && s[end] < utf8.RuneSelf && strings.IndexByte(bareStops, s[end]) < 0 {
		mark = mark || isDigit(s[end]) || s[end] == '+' || s[end] == '='
		end++
	}
	return mark && end-i >= 6 && !portRe.MatchString(s[i:end])
}

// lineEnd is where the value of an Authorization name ends: at the end of its
// line, or before that at the quote that closes the text the pair is in. That
// is the quote right before the name; without one, a quote that does not open
// a parameter's value.
func lineEnd(s string, h pairHead) int {
	size := len(s)
	if nl := strings.IndexAny(s[h.value:], "\r\n"); nl >= 0 {
		size = h.value + nl
	}
	if at := h.start - 1; at >= 0 && !h.quotedName && strings.IndexByte("\"'`", s[at]) >= 0 {
		slashes := 0
		for slashes < 7 && at-slashes > 0 && s[at-slashes-1] == '\\' {
			slashes++
		}
		end, _ := quotedEnd(s, h.value, size, slashes, s[at])
		return end
	}
	run := 0
	for i := h.value; i < size; {
		c := s[i]
		if c == '\\' {
			run++
			i++
			continue
		}
		if c == '"' || c == '\'' || c == '`' {
			if at := i - run; at > h.value && (strings.IndexByte(" \t,(=", s[at-1]) < 0 || s[at-2:at] == "==") {
				return at
			}
			_, i = quotedEnd(s, i+1, size, run, c)
			run = 0
			continue
		}
		run = 0
		i++
	}
	return size
}

// tokenEnd is where the credential after a scheme ends: x, "x" or token="x".
func tokenEnd(s string, i int, colon bool) int {
	end := bareEnd(s, i, colon)
	if end == i || s[end-1] == '=' {
		if open, slashes, ok := quoteAt(s, end); ok {
			_, end = quotedEnd(s, open, len(s), slashes, s[open-1])
		}
	}
	return end
}

// bareValueEnd is where the unquoted value of h ends, or its start when it is
// not a credential.
func bareValueEnd(s string, h pairHead, weak, authorization bool) int {
	i, colon := h.value, h.sep == ":" || h.sep == "=>"
	if colon && proseAt(s, i) {
		return i
	}
	if m := schemeRe.FindString(s[i:]); m != "" && i+len(m) < len(s) {
		word, at := strings.ToLower(strings.TrimRight(m, " \t")), i+len(m)
		if schemes[word] || paramSchemes[word] {
			if colon && proseAt(s, at) {
				return i
			}
			if authorization || paramSchemes[word] {
				return lineEnd(s, h)
			}
			if end := tokenEnd(s, at, colon); end > at {
				return end
			}
		}
	}
	if authorization && colon {
		return lineEnd(s, h)
	}
	if weak && !weakAt(s, i) {
		return i
	}
	return bareEnd(s, i, colon)
}

// pairHead is a name and the separator after it.
type pairHead struct {
	name       string
	start      int // of the name
	sep        string
	value      int // where the value would start
	next       int // past the separator
	quotedName bool
	spaced     bool
}

func isNameByte(c byte) bool {
	return isWordByte(c) || c == '.' || c == '[' || c == ']' || c == '-'
}

// nextHead finds the next name and separator at or after pos: 1 to 64 name
// bytes, a closing quote and its backslashes, at most 32 blanks, then "=>",
// ":=", ":" or one to three "=", and at most 32 blanks.
func nextHead(s string, pos int) (pairHead, bool) {
	for i := pos; i < len(s); i++ {
		if s[i] != ':' && s[i] != '=' {
			continue
		}
		at := i
		for at > pos && i-at < 32 && (s[at-1] == ' ' || s[at-1] == '\t') {
			at--
		}
		h := pairHead{spaced: at < i}
		if at > pos && (s[at-1] == '"' || s[at-1] == '\'' || s[at-1] == '`') {
			h.quotedName = true
			at--
			for n := 0; at > pos && n < 7 && s[at-1] == '\\'; n++ {
				at--
			}
		}
		h.start = at
		for h.start > pos && at-h.start < 64 && isNameByte(s[h.start-1]) {
			h.start--
		}
		if h.start == at {
			continue
		}
		h.name, h.next = s[h.start:at], i+1
		switch {
		case s[i] == '=' && strings.HasPrefix(s[i+1:], ">"), s[i] == ':' && strings.HasPrefix(s[i+1:], "="):
			h.next++
		case s[i] == '=':
			for h.next < len(s) && h.next-i < 3 && s[h.next] == '=' {
				h.next++
			}
		}
		h.sep, h.value = s[i:h.next], h.next
		for h.value < len(s) && h.value-h.next < 32 && (s[h.value] == ' ' || s[h.value] == '\t') {
			h.value++
			h.spaced = true
		}
		return h, true
	}
	return pairHead{}, false
}

// wordBefore is the word of 1 to 16 letters and the one space before at, not
// looking before from.
func wordBefore(s string, at, from int) string {
	end := at - 1
	if end <= from || s[end] != ' ' {
		return ""
	}
	i := end
	for i > from && end-i < 16 && isWordByte(s[i-1]) && s[i-1] != '_' && !isDigit(s[i-1]) {
		i--
	}
	return s[i:end]
}

// scrubNamed is scrubNamed in errors-js/scrub.ts.
func scrubNamed(s string) string {
	var b strings.Builder
	last, pos := 0, 0
	for {
		h, ok := nextHead(s, pos)
		if !ok {
			break
		}
		start, value, sep := h.start, h.value, h.sep
		pos = h.next
		segments := keySegments(h.name)
		// "API key: x", "Session ID: x": the word before belongs to the name.
		if len(segments) == 1 && (segments[0] == "key" || segments[0] == "id") {
			if w := wordBefore(s, start, last); w != "" {
				segments = append([]string{strings.ToLower(w)}, segments...)
			}
		}
		if !isKeyDenylisted(strings.Join(segments, "_")) {
			continue
		}
		tail := segments[len(segments)-1]
		if open, slashes, ok := quoteAt(s, value); ok {
			if sep == ":" && !h.quotedName && errorTails[tail] {
				continue
			}
			end, next := quotedEnd(s, open, len(s), slashes, s[open-1])
			if end > open {
				b.WriteString(s[last:open])
				b.WriteString(scrubbed)
				last = end
			}
			pos = next
			continue
		}
		weak := false
		switch {
		case sep == ":":
			if !h.quotedName {
				if value < len(s) && s[value] == ':' || !h.spaced && strings.HasPrefix(s[value:], "//") {
					continue // Token::New, session://
				}
				if messageTails[tail] {
					continue
				}
				var whole bool
				if weak, whole = credentialIn(segments); !whole && !h.spaced &&
					strings.ContainsAny(h.name, ".-") && portRe.MatchString(s[value:]) {
					continue // token.ts:12:5, token-service:8080
				}
			}
		case sep == "=>":
			if !h.quotedName && h.name[0] != '[' && (start == 0 || s[start-1] != ':') {
				continue // an arrow function
			}
		case h.spaced: // "secret = not set" is prose or code
			continue
		}
		if end := bareValueEnd(s, h, weak, tail == "authorization"); end > value {
			b.WriteString(s[last:value])
			b.WriteString(scrubbed)
			last, pos = end, end
		}
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}
