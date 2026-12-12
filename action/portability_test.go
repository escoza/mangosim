package action

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// portabilityRule is one bash 3.2 / BSD userland portability rule checked
// against every action/*.sh script.
type portabilityRule struct {
	name  string                         // short identifier printed in findings
	check func(code, masked string) bool // reports whether a line violates this rule; code has comments stripped, masked also blanks single-quoted literals
}

// cmdPrefix matches the start of a shell command position (beginning of line,
// separator, pipeline, subshell, command substitution, keyword, or prefix
// wrapper such as env/command/nohup/nice and leading VAR=val assignments).
const cmdPrefix = `(?:^|[;&|(` + "`" + `!]|&&|\|\||\$\(|\b(?:if|then|elif|else|do|while|until|exec|builtin)\b)[ \t]*(?:(?:env[ \t]+(?:-u[ \t]+[^ \t]+[ \t]+|-[^ \t]+[ \t]+|[A-Za-z_][A-Za-z0-9_]*=[^ \t]*[ \t]+)*|(?:command|nohup|nice)[ \t]+(?:-[^ \t]+[ \t]+)*)|[A-Za-z_][A-Za-z0-9_]*=[^ \t]*[ \t]+)*`

var (
	reCaseMod       = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*(?:\[[@*0-9A-Za-z_]+\])?[,^]`)
	reMapfile       = regexp.MustCompile(cmdPrefix + `(?:mapfile|readarray)(?:[ \t;)|&]|$)`)
	reDeclareA      = regexp.MustCompile(cmdPrefix + `(?:declare|typeset|local)(?:[ \t]+-[a-zA-Z]+)*[ \t]+-[a-zA-Z]*A[a-zA-Z]*(?:[ \t]|$)`)
	reTestV         = regexp.MustCompile(`(?:(?:\[\[|\[|\btest)[ \t]+(?:![ \t]+)?|\[\[[^\n]*?(?:&&|\|\||\()[ \t]*(?:![ \t]+)?)-v[ \t]+`)
	reLocalN        = regexp.MustCompile(cmdPrefix + `(?:local|declare|typeset)(?:[ \t]+-[a-zA-Z]+)*[ \t]+-[a-zA-Z]*n[a-zA-Z]*(?:[ \t]|$)`)
	rePrintfVSub    = regexp.MustCompile(cmdPrefix + `printf[ \t]+-v[ \t]+['"]?[A-Za-z_][A-Za-z0-9_]*\[`)
	rePrintfVArr    = regexp.MustCompile(cmdPrefix + `printf[ \t]+-v[ \t]+[^;&|\n]*\$\{[^}\n]*\[[@*]\]`)
	reReadlinkF     = regexp.MustCompile(cmdPrefix + `readlink(?:[ \t]+-[^ \t]*)*[ \t]+(?:-[a-zA-Z]*[fem][a-zA-Z]*|--canonicalize(?:-[a-z]+)?)(?:[ \t]|$)`)
	reRealpath      = regexp.MustCompile(cmdPrefix + `realpath(?:[ \t;)|&]|$)`)
	reSedINoSuffix  = regexp.MustCompile(cmdPrefix + `sed(?:[ \t]+-[^ \t]+)*[ \t]+(?:-[a-zA-Z]*i(?:''|""|[ \t]|$)|--in-place(?:=|[ \t]|$))`)
	reGrepP         = regexp.MustCompile(cmdPrefix + `grep(?:[ \t]+-[^ \t]+)*[ \t]+(?:-[a-zA-Z]*P[a-zA-Z]*|--perl-regexp)(?:[ \t]|$)`)
	reDateD         = regexp.MustCompile(cmdPrefix + `date(?:[ \t]+-[^ \t]+)*[ \t]+(?:-[a-zA-Z]*d|--date(?:=|[ \t]|$))`)
	reStatC         = regexp.MustCompile(cmdPrefix + `stat(?:[ \t]+-[^ \t]+)*[ \t]+(?:-[a-zA-Z]*c|--format(?:=|[ \t]|$)|--printf(?:=|[ \t]|$))`)
	reTimeoutCmd    = regexp.MustCompile(cmdPrefix + `timeout(?:[ \t;)|&]|$)`)
	reArrayHead     = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\[([@*])\](.*)$`)
	reIdentAssign   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	reMktempShortOK = regexp.MustCompile(`^-[dqu]+$`)

	reCaseFallthrough   = regexp.MustCompile(`;;?&`)
	rePipeStderr        = regexp.MustCompile(`\|&`)
	reDeclareCase       = regexp.MustCompile(cmdPrefix + `(?:declare|typeset|local)(?:[ \t]+-[a-zA-Z]+)*[ \t]+-[a-zA-Z]*[lu][a-zA-Z]*(?:[ \t]|$)`)
	reNegativeSubscript = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*\[[ \t]*-\d`)
	reUnsetNegSubscript = regexp.MustCompile(cmdPrefix + `unset[ \t]+(?:-[a-zA-Z]+[ \t]+)*['"]?[A-Za-z_][A-Za-z0-9_]*\[[ \t]*-\d`)
	reParamTransform    = regexp.MustCompile(`\$\{[^}]*@[QEPAaUuLK]\}`)
)

// portabilityRules holds every bash 3.2 and BSD userland hazard checked on
// action/*.sh.
var portabilityRules = []portabilityRule{
	{"case-mod", func(_, masked string) bool { return reCaseMod.MatchString(masked) }},
	{"mapfile", func(_, masked string) bool { return reMapfile.MatchString(masked) }},
	{"declare-A", func(_, masked string) bool { return reDeclareA.MatchString(masked) }},
	{"test-v", func(_, masked string) bool { return reTestV.MatchString(masked) }},
	{"local-n", func(_, masked string) bool { return reLocalN.MatchString(masked) }},
	{"printf-v-array", func(code, masked string) bool {
		return rePrintfVSub.MatchString(code) || rePrintfVArr.MatchString(masked)
	}},
	{"empty-array-expand", func(_, masked string) bool { return hasUnguardedArrayExpand(masked, nil) }},
	{"readlink-f", func(_, masked string) bool { return reReadlinkF.MatchString(masked) }},
	{"realpath", func(_, masked string) bool { return reRealpath.MatchString(masked) }},
	{"sed-i-nosuffix", func(_, masked string) bool { return reSedINoSuffix.MatchString(masked) }},
	{"grep-P", func(_, masked string) bool { return reGrepP.MatchString(masked) }},
	{"date-d", func(_, masked string) bool { return reDateD.MatchString(masked) }},
	{"stat-c", func(_, masked string) bool { return reStatC.MatchString(masked) }},
	{"mktemp-notemplate", func(code, _ string) bool { return hasNonPortableMktemp(code) }},
	{"timeout-cmd", func(_, masked string) bool { return reTimeoutCmd.MatchString(masked) }},
	{"case-fallthrough", func(_, masked string) bool { return reCaseFallthrough.MatchString(masked) }},
	{"pipe-stderr", func(_, masked string) bool { return rePipeStderr.MatchString(masked) }},
	{"declare-case", func(_, masked string) bool { return reDeclareCase.MatchString(masked) }},
	{"negative-subscript", func(code, masked string) bool {
		return reNegativeSubscript.MatchString(masked) || reUnsetNegSubscript.MatchString(code)
	}},
	{"param-transform", func(_, masked string) bool { return reParamTransform.MatchString(masked) }},
}

// parsePortableOK checks a trailing shell comment for the allow-list marker
// `# portable-ok: <non-empty reason>`. A marker without a colon or with an
// empty reason fails closed (malformed=true, ok=false).
func parsePortableOK(comment string) (ok, malformed bool) {
	s := strings.TrimPrefix(comment, "#")
	s = strings.TrimLeft(s, " \t")
	if !strings.HasPrefix(s, "portable-ok") {
		return false, false
	}
	rest := strings.TrimPrefix(s, "portable-ok")
	if rest == "" || rest[0] == ' ' || rest[0] == '\t' {
		return false, true
	}
	if rest[0] != ':' {
		// Look-alike tag such as portable-ok-ish: not an allow-list marker.
		return false, false
	}
	if strings.TrimSpace(rest[1:]) == "" {
		return false, true
	}
	return true, false
}

// scanShellLine splits line into its shell code and trailing comment, builds a
// copy of code with single-quoted literals blanked to spaces, and tracks
// multi-line single-quoted state across lines. When startSingle is true, text
// before the closing single quote is blanked in both code and masked so a
// multi-line jq/awk body cannot false-positive on its closing line.
func scanShellLine(line string, startSingle bool) (code, masked, comment string, nextSingle bool) {
	inSingle := startSingle
	inDouble := false
	escaped := false
	paramDepth := 0
	codeEnd := len(line)

	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if inDouble {
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		if ch == '\'' {
			inSingle = true
			continue
		}
		if ch == '"' {
			inDouble = true
			continue
		}
		if ch == '$' && i+1 < len(line) && line[i+1] == '{' {
			paramDepth++
			i++
			continue
		}
		if ch == '}' && paramDepth > 0 {
			paramDepth--
			continue
		}
		if ch == '#' && paramDepth == 0 && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			codeEnd = i
			comment = line[i:]
			break
		}
	}

	rawCode := strings.TrimRight(line[:codeEnd], " \t")
	code = rawCode
	if startSingle {
		if closeIdx := strings.IndexByte(rawCode, '\''); closeIdx >= 0 {
			code = strings.Repeat(" ", closeIdx+1) + rawCode[closeIdx+1:]
		} else {
			code = ""
		}
	}
	return code, maskSingleFrom(rawCode, startSingle), comment, inSingle
}

// maskSingleFrom replaces characters inside unquoted single-quoted literals
// with spaces (keeping the surrounding quotes), starting from startSingle.
func maskSingleFrom(s string, startSingle bool) string {
	var b strings.Builder
	b.Grow(len(s))
	inSingle := startSingle
	inDouble := false
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
				b.WriteByte(ch)
			} else {
				b.WriteByte(' ')
			}
			continue
		}
		if escaped {
			escaped = false
			b.WriteByte(ch)
			continue
		}
		if ch == '\\' {
			escaped = true
			b.WriteByte(ch)
			continue
		}
		if inDouble {
			if ch == '"' {
				inDouble = false
			}
			b.WriteByte(ch)
			continue
		}
		if ch == '\'' {
			inSingle = true
			b.WriteByte(ch)
			continue
		}
		if ch == '"' {
			inDouble = true
			b.WriteByte(ch)
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

// hasUnguardedArrayExpand reports whether s contains an unguarded ${arr[@]} or
// ${arr[*]} parameter expansion that errors on an empty array under set -u in
// bash 3.2. Safe forms: ${#arr[@]} (length), ${arr[@]+...} / ${arr[@]:+...},
// and ${arr[@]-...} / ${arr[@]:-...}. The guarded set names arrays already
// guaranteed non-empty by an enclosing + / - expansion.
func hasUnguardedArrayExpand(s string, guarded map[string]bool) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] != '$' || i+1 >= len(s) || s[i+1] != '{' {
			continue
		}
		end := matchBrace(s, i+1)
		if end < 0 {
			continue
		}
		body := s[i+2 : end]
		if checkParamBody(body, guarded) {
			return true
		}
		i = end
	}
	return false
}

// matchBrace returns the index of the closing '}' matching the '{' at open,
// respecting nested ${...}, quotes and backslash escapes, or -1 if unmatched.
func matchBrace(s string, open int) int {
	depth := 0
	inSingle := false
	inDouble := false
	escaped := false
	for i := open; i < len(s); i++ {
		ch := s[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = true
			continue
		}
		if ch == '"' {
			inDouble = !inDouble
			continue
		}
		if ch == '{' {
			depth++
		} else if ch == '}' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// checkParamBody inspects the interior of ${...} for an unguarded array
// expansion.
func checkParamBody(body string, guarded map[string]bool) bool {
	if strings.HasPrefix(body, "#") {
		// ${#arr[@]} returns 0 on an empty array under set -u in bash 3.2.
		return false
	}
	if strings.HasPrefix(body, "!") {
		// Indirect/key expansion ${!arr[@]} errors on an empty array under set -u in bash 3.2.
		if m := reArrayHead.FindStringSubmatch(body[1:]); m != nil && m[3] == "" {
			return !guarded[m[1]]
		}
	}
	if m := reArrayHead.FindStringSubmatch(body); m != nil {
		name, rest := m[1], m[3]
		switch {
		case strings.HasPrefix(rest, ":+"), strings.HasPrefix(rest, "+"),
			strings.HasPrefix(rest, ":-"), strings.HasPrefix(rest, "-"):
			after := rest[1:]
			if strings.HasPrefix(rest, ":") {
				after = rest[2:]
			}
			next := make(map[string]bool, len(guarded)+1)
			for k, v := range guarded {
				next[k] = v
			}
			// Inside ${arr[@]+...}, arr is non-empty; inside ${arr[@]-...}, arr
			// is empty, so only +/:+ guards nested references to arr itself.
			if strings.HasPrefix(rest, "+") || strings.HasPrefix(rest, ":+") {
				next[name] = true
			}
			return hasUnguardedArrayExpand(after, next)
		default:
			if !guarded[name] {
				return true
			}
			return hasUnguardedArrayExpand(rest, guarded)
		}
	}
	// Scalar parameter expansion such as ${FOO:-"${arr[@]}"} may contain an
	// unguarded array expansion inside its word.
	return hasUnguardedArrayExpand(body, guarded)
}

// hasNonPortableMktemp reports whether code invokes mktemp without a template
// containing XXX or with GNU-only options (-p, --tmpdir, -t, long options).
func hasNonPortableMktemp(code string) bool {
	for _, seg := range splitShellCommands(code) {
		words := splitShellWords(seg)
		words = stripCommandPrefixes(words)
		if len(words) == 0 || words[0] != "mktemp" {
			continue
		}
		if mktempArgsBad(words[1:]) {
			return true
		}
	}
	return false
}

// splitShellCommands splits code into simple command segments at unquoted
// command separators and also extracts inner $(...) and `...` substitutions so
// mktemp inside command substitutions is checked too.
func splitShellCommands(code string) []string {
	var segs []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false

	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			segs = append(segs, s)
		}
		cur.Reset()
	}

	for i := 0; i < len(code); i++ {
		ch := code[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			cur.WriteByte(ch)
			continue
		}
		if escaped {
			escaped = false
			cur.WriteByte(ch)
			continue
		}
		if ch == '\\' {
			escaped = true
			cur.WriteByte(ch)
			continue
		}
		if ch == '$' && i+1 < len(code) && code[i+1] == '(' {
			if end := matchParen(code, i+1); end > i+1 {
				segs = append(segs, splitShellCommands(code[i+2:end])...)
				cur.WriteString(code[i : end+1])
				i = end
				continue
			}
		}
		if ch == '`' {
			if end := strings.IndexByte(code[i+1:], '`'); end >= 0 {
				segs = append(segs, splitShellCommands(code[i+1:i+1+end])...)
				cur.WriteString(code[i : i+1+end+1])
				i = i + 1 + end
				continue
			}
		}
		if inDouble {
			if ch == '"' {
				inDouble = false
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '\'' {
			inSingle = true
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' {
			inDouble = true
			cur.WriteByte(ch)
			continue
		}
		switch ch {
		case ';', '|', '&', '(', ')', '\n':
			flush()
		default:
			cur.WriteByte(ch)
		}
	}
	flush()
	return segs
}

// matchParen returns the index of the ')' matching '(' at open, respecting
// quotes and nested parentheses, or -1 if unmatched.
func matchParen(s string, open int) int {
	depth := 0
	inSingle := false
	inDouble := false
	escaped := false
	for i := open; i < len(s); i++ {
		ch := s[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = true
			continue
		}
		if ch == '"' {
			inDouble = !inDouble
			continue
		}
		if !inDouble {
			if ch == '(' {
				depth++
			} else if ch == ')' {
				depth--
				if depth == 0 {
					return i
				}
			}
		}
	}
	return -1
}

// splitShellWords tokenises one simple command into words, stripping outer
// quotes from each word while keeping quoted whitespace together.
func splitShellWords(seg string) []string {
	var words []string
	var cur strings.Builder
	hasWord := false
	inSingle := false
	inDouble := false
	escaped := false

	for i := 0; i < len(seg); i++ {
		ch := seg[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		if escaped {
			escaped = false
			cur.WriteByte(ch)
			hasWord = true
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if inDouble {
			if ch == '"' {
				inDouble = false
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
			hasWord = true
		case '"':
			inDouble = true
			hasWord = true
		case ' ', '\t':
			if hasWord {
				words = append(words, cur.String())
				cur.Reset()
				hasWord = false
			}
		default:
			cur.WriteByte(ch)
			hasWord = true
		}
	}
	if hasWord {
		words = append(words, cur.String())
	}
	return words
}

// stripCommandPrefixes drops leading shell keywords, VAR=val assignments, and
// wrapper commands (env, command, nohup, nice) to expose the command word.
func stripCommandPrefixes(words []string) []string {
	for len(words) > 0 {
		w := words[0]
		switch {
		case w == "!" || w == "if" || w == "then" || w == "elif" || w == "else" ||
			w == "do" || w == "while" || w == "until" || w == "exec":
			words = words[1:]
		case reIdentAssign.MatchString(w):
			words = words[1:]
		case w == "env":
			words = words[1:]
			for len(words) > 0 {
				if words[0] == "-u" && len(words) >= 2 {
					words = words[2:]
				} else if strings.HasPrefix(words[0], "-") || reIdentAssign.MatchString(words[0]) {
					words = words[1:]
				} else {
					break
				}
			}
		case w == "command" || w == "nohup" || w == "nice":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				words = words[1:]
			}
		default:
			return words
		}
	}
	return words
}

// mktempArgsBad reports whether a mktemp argument list lacks a portable
// positional template containing XXX or uses GNU-only or BSD-incompatible
// flags.
func mktempArgsBad(args []string) bool {
	var positional []string
	optsDone := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		// Stop at redirections such as 2>/dev/null.
		if !optsDone && (strings.HasPrefix(a, ">") || strings.HasPrefix(a, "<") || strings.HasPrefix(a, "2>") || strings.HasPrefix(a, "1>")) {
			break
		}
		if !optsDone && a == "--" {
			optsDone = true
			continue
		}
		if !optsDone && strings.HasPrefix(a, "-") && a != "-" {
			if reMktempShortOK.MatchString(a) {
				continue
			}
			// -p, --tmpdir, -t, --directory, etc. are not portable across GNU and BSD.
			return true
		}
		positional = append(positional, a)
	}
	if len(positional) != 1 {
		return true
	}
	return !strings.Contains(positional[0], "XXX")
}

// heredoc is one `<<` redirection whose body starts on the next line.
type heredoc struct {
	word      string // end word, after quote or backslash removal
	quoted    bool   // body is literal (end word was quoted or escaped)
	stripTabs bool   // <<- strips leading tabs from body and end lines
	line      int    // line of the redirection, for the unterminated report
}

// heredocWordEnd are the characters that end an unquoted heredoc word.
const heredocWordEnd = " \t;&|<>()"

// findHeredocs returns the heredocs that code opens. startSingle is the
// single-quote state carried into the line. A here-string (<<<) is not a
// heredoc; code should already have its trailing comment removed.
func findHeredocs(code string, startSingle bool) (found []heredoc, two bool) {
	inSingle := startSingle
	inDouble := false
	escaped := false
	// dqParens holds one frame per open command substitution that began inside
	// a double-quoted string. Each frame counts the unquoted parentheses still
	// open in it, so a `)` inside `"$(...)"` returns to the string: a `<<` in
	// the substitution is shell code, while a `<<` in the plain string is text.
	var dqParens []int
	for i := 0; i < len(code); i++ {
		ch := code[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if inDouble {
			if ch == '"' {
				inDouble = false
			} else if ch == '$' && i+1 < len(code) && code[i+1] == '(' {
				dqParens = append(dqParens, 1)
				inDouble = false
				i++
			}
			continue
		}
		if ch == '\'' {
			inSingle = true
			continue
		}
		if ch == '"' {
			inDouble = true
			continue
		}
		if ch == '$' && i+1 < len(code) && code[i+1] == '(' {
			if len(dqParens) > 0 {
				dqParens[len(dqParens)-1]++
			}
			i++
			continue
		}
		if len(dqParens) > 0 {
			switch ch {
			case '(':
				dqParens[len(dqParens)-1]++
			case ')':
				dqParens[len(dqParens)-1]--
				if dqParens[len(dqParens)-1] == 0 {
					dqParens = dqParens[:len(dqParens)-1]
					inDouble = true
				}
			}
		}
		if ch != '<' || i+1 >= len(code) || code[i+1] != '<' {
			continue
		}
		if i+2 < len(code) && code[i+2] == '<' {
			i += 2 // here-string
			continue
		}
		h := heredoc{}
		j := i + 2
		if j < len(code) && code[j] == '-' {
			h.stripTabs = true
			j++
		}
		for j < len(code) && (code[j] == ' ' || code[j] == '\t') {
			j++
		}
		if j < len(code) && (code[j] == '\'' || code[j] == '"') {
			q := code[j]
			if end := strings.IndexByte(code[j+1:], q); end >= 0 {
				h.word = code[j+1 : j+1+end]
				h.quoted = true
				j = j + 1 + end + 1
			} else {
				h.word = code[j+1:]
				h.quoted = true
				j = len(code)
			}
		} else {
			if j < len(code) && code[j] == '\\' {
				h.quoted = true
				j++
			}
			start := j
			for j < len(code) && strings.IndexByte(heredocWordEnd, code[j]) < 0 {
				j++
			}
			h.word = code[start:j]
		}
		found = append(found, h)
		i = j - 1
	}
	return found, len(found) > 1
}

// checkPortabilityScript scans one shell script and returns one finding string
// per bash 3.2 / BSD portability violation or allow-list error.
func checkPortabilityScript(path, content string) []string {
	var findings []string
	lines := strings.Split(content, "\n")
	inSingle := false
	var pending []heredoc
	restoreSingle := false
	skipBodies := false

	for i, line := range lines {
		lineno := i + 1
		var code, masked, comment string
		startSingle, nextSingle := false, false

		if len(pending) > 0 {
			body := line
			if pending[0].stripTabs {
				body = strings.TrimLeft(body, "\t")
			}
			if body == pending[0].word {
				pending = pending[1:]
				if len(pending) == 0 {
					inSingle = restoreSingle
					skipBodies = false
				}
				continue
			}
			if pending[0].quoted || skipBodies {
				continue
			}
			// An unquoted body is expanded by bash, so check it with quotes
			// and comment markers treated as ordinary text.
			code, masked = line, line
		} else {
			startSingle = inSingle
			code, masked, comment, nextSingle = scanShellLine(line, startSingle)
			inSingle = nextSingle
			rawCode := strings.TrimRight(strings.TrimSuffix(line, comment), " \t")
			if hs, two := findHeredocs(rawCode, startSingle); len(hs) > 0 {
				if two {
					findings = append(findings, fmt.Sprintf("%s:%d: two heredocs on one line: %s", path, lineno, strings.TrimSpace(code)))
					skipBodies = true
				}
				for k := range hs {
					hs[k].line = lineno
				}
				pending = hs
				restoreSingle = nextSingle
			}
		}

		allowOK, allowBad := parsePortableOK(comment)
		if allowBad {
			findings = append(findings, fmt.Sprintf("%s:%d: malformed portable-ok comment (want \"# portable-ok: <reason>\"): %s", path, lineno, strings.TrimSpace(comment)))
		}
		if strings.TrimSpace(code) == "" || (startSingle && nextSingle) {
			if allowOK {
				findings = append(findings, fmt.Sprintf("%s:%d: stale portable-ok comment on a blank, comment or single-quoted line", path, lineno))
			}
			continue
		}

		var hit []string
		for _, r := range portabilityRules {
			if r.check(code, masked) {
				hit = append(hit, r.name)
			}
		}
		if len(hit) > 0 {
			if !allowOK {
				findings = append(findings, fmt.Sprintf("%s:%d: non-portable construct (%s): %s", path, lineno, strings.Join(hit, ", "), strings.TrimSpace(code)))
			}
		} else if allowOK {
			findings = append(findings, fmt.Sprintf("%s:%d: stale portable-ok comment (no non-portable construct on this line): %s", path, lineno, strings.TrimSpace(code)))
		}
	}
	if len(pending) > 0 {
		findings = append(findings, fmt.Sprintf("%s:%d: unterminated heredoc %s", path, pending[0].line, pending[0].word))
	}
	if inSingle {
		findings = append(findings, fmt.Sprintf("%s: unclosed single quote at EOF", path))
	}
	return findings
}

// TestActionScriptsPortable checks every action/*.sh script for constructs that
// fail under Apple's /bin/bash 3.2 or BSD userland. A provably safe line may
// carry a trailing `# portable-ok: <reason>` comment; stale or malformed
// comments fail closed.
func TestActionScriptsPortable(t *testing.T) {
	scripts, err := filepath.Glob("*.sh")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(scripts)
	if len(scripts) == 0 {
		t.Fatal("glob *.sh matched no scripts")
	}
	for _, want := range []string{"collect.sh", "enforce.sh", "install.sh", "install_test.sh", "race.sh", "run.sh"} {
		if !slices.Contains(scripts, want) {
			t.Fatalf("glob *.sh missing %s (got %v)", want, scripts)
		}
	}
	for _, sc := range scripts {
		b, err := os.ReadFile(sc)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range checkPortabilityScript(sc, string(b)) {
			t.Error(f)
		}
	}
}

// TestPortabilityCheckRules pins every rule of portabilityRules with failing
// constructs, clean counterparts, look-alikes and malformed bypass attempts.
func TestPortabilityCheckRules(t *testing.T) {
	cases := []struct {
		name     string // subtest description
		script   string // shell snippet to scan
		wantRule string // expected rule substring in finding, or "" when clean
	}{
		// 1. case-mod: ${var,,} / ${var^^}
		{"case-mod lower all", `x="${var,,}"`, "case-mod"},
		{"case-mod upper all", `x="${var^^}"`, "case-mod"},
		{"case-mod lower one", `x="${var,}"`, "case-mod"},
		{"case-mod upper one", `x="${var^}"`, "case-mod"},
		{"case-mod array", `x="${arr[@],,}"`, "case-mod"},
		{"case-mod clean default with comma", `x="${var:-a,b}"`, ""},
		{"case-mod clean case pattern", `,,) std="a" ;;`, ""},
		{"case-mod clean single-quoted literal", `echo '${var,,}'`, ""},

		// 2. mapfile / readarray
		{"mapfile bare", `mapfile -t lines < file`, "mapfile"},
		{"readarray bare", `readarray -t lines < file`, "mapfile"},
		{"mapfile after pipe", `printf 'a\n' | mapfile -t x`, "mapfile"},
		{"mapfile builtin", `builtin mapfile -t x`, "mapfile"},
		{"mapfile clean echo", `echo mapfile readarray`, ""},
		{"mapfile clean var", `mapfile_count=1`, ""},

		// 3. declare -A
		{"declare -A", `declare -A seen`, "declare-A"},
		{"declare -gA", `declare -gA seen=()`, "declare-A"},
		{"declare -r -A", `declare -r -A seen`, "declare-A"},
		{"local -A", `local -A m=()`, "declare-A"},
		{"typeset -A", `typeset -A m`, "declare-A"},
		{"declare -a indexed ok", `declare -a arr=()`, ""},
		{"declare -x ok", `declare -x A=1`, ""},

		// 4. [[ -v
		{"double-bracket -v", `if [[ -v FOO ]]; then echo ok; fi`, "test-v"},
		{"double-bracket ! -v", `if [[ ! -v FOO ]]; then echo ok; fi`, "test-v"},
		{"double-bracket compound -v", `if [[ -n "$x" && -v FOO ]]; then echo ok; fi`, "test-v"},
		{"single-bracket -v", `if [ -v FOO ]; then echo ok; fi`, "test-v"},
		{"test -v", `if test -v FOO; then echo ok; fi`, "test-v"},
		{"clean compare -v", `if [ "$1" = -v ]; then echo ok; fi`, ""},
		{"clean grep -v", `grep -v foo bar`, ""},
		{"clean double-bracket -z", `if [[ -z "$x" ]]; then echo ok; fi`, ""},

		// 5. local -n
		{"local -n", `local -n ref=$1`, "local-n"},
		{"local -rn", `local -rn ref=$1`, "local-n"},
		{"declare -n", `declare -n ref=target`, "local-n"},
		{"typeset -n", `typeset -n ref=target`, "local-n"},
		{"local clean var", `local name=$1`, ""},
		{"local -r clean", `local -r name=$1`, ""},

		// 6. printf -v with arrays
		{"printf -v subscript bare", `printf -v arr[0] '%s' hi`, "printf-v-array"},
		{"printf -v subscript quoted", `printf -v 'arr[0]' '%s' hi`, "printf-v-array"},
		{"printf -v array expansion", `printf -v out '%s, ' "${arr[@]}"`, "printf-v-array"},
		{"printf -v scalar clean", `printf -v out '%s' "$x"`, ""},
		{"printf plain clean", `printf '%s\n' "$x"`, ""},

		// 7. "${arr[@]}" unguarded under set -u
		{"array expand bare", `mangosim env "${envargs[@]}"`, "empty-array-expand"},
		{"array expand for", `for f in "${reports[@]}"; do echo "$f"; done`, "empty-array-expand"},
		{"array expand star", `echo "${arr[*]}"`, "empty-array-expand"},
		{"array expand slice", `echo "${arr[@]:1}"`, "empty-array-expand"},
		{"array expand indirect keys", `echo "${!arr[@]}"`, "empty-array-expand"},
		{"array expand wrong guard var", `mangosim env ${other[@]+"${envargs[@]}"}`, "empty-array-expand"},
		{"array expand second unguarded", `echo ${a[@]+"${a[@]}"} "${b[@]}"`, "empty-array-expand"},
		{"array expand inside scalar fallback", `echo "${FOO:-"${arr[@]}"}"`, "empty-array-expand"},
		{"array expand inside dash fallback", `echo "${a[@]-"${a[@]}"}"`, "empty-array-expand"},
		{"array expand guarded plus clean", `mangosim env ${envargs[@]+"${envargs[@]}"}`, ""},
		{"array expand guarded colon-plus clean", `for f in ${reports[@]:+"${reports[@]}"}; do echo "$f"; done`, ""},
		{"array expand guarded colon-dash clean", `jq -s '.' "${reports[@]:-/dev/null}"`, ""},
		{"array length clean", `if [ "${#reports[@]}" -gt 0 ]; then echo ok; fi`, ""},
		{"array numeric index clean", `rc="${PIPESTATUS[0]}"`, ""},

		// 8. readlink -f
		{"readlink -f", `p=$(readlink -f "$0")`, "readlink-f"},
		{"readlink -nf", `p=$(readlink -nf "$0")`, "readlink-f"},
		{"readlink --canonicalize", `p=$(readlink --canonicalize "$0")`, "readlink-f"},
		{"readlink -e", `p=$(readlink -e "$0")`, "readlink-f"},
		{"readlink clean bare", `p=$(readlink "$0")`, ""},
		{"readlink clean -n", `p=$(readlink -n "$0")`, ""},

		// 9. realpath
		{"realpath bare", `p=$(realpath .)`, "realpath"},
		{"realpath in pipeline", `echo ok; realpath "$1"`, "realpath"},
		{"realpath clean var", `realpath_dir=.`, ""},
		{"realpath clean echo", `echo realpath`, ""},

		// 10. sed -i without suffix
		{"sed -i bare", `sed -i 's/a/b/' file`, "sed-i-nosuffix"},
		{"sed -i -e", `sed -i -e 's/a/b/' file`, "sed-i-nosuffix"},
		{"sed -E -i", `sed -E -i 's/a/b/' file`, "sed-i-nosuffix"},
		{"sed -Ei bundled", `sed -Ei 's/a/b/' file`, "sed-i-nosuffix"},
		{"sed -i empty single", `sed -i '' 's/a/b/' file`, "sed-i-nosuffix"},
		{"sed -i attached empty single", `sed -i'' 's/a/b/' file`, "sed-i-nosuffix"},
		{"sed -i empty double", `sed -i "" 's/a/b/' file`, "sed-i-nosuffix"},
		{"sed --in-place", `sed --in-place 's/a/b/' file`, "sed-i-nosuffix"},
		{"sed -i.bak clean", `sed -i.bak 's/a/b/' file`, ""},
		{"sed -nE clean", `sed -nE 's/^FAIL[[:space:]]+([^[:space:]]+).*/\1/p' f`, ""},
		{"sed -e clean", `sed -e 's/a/b/i' f`, ""},

		// 11. grep -P
		{"grep -P", `grep -P '\d+' f`, "grep-P"},
		{"grep -oP", `grep -oP 'foo' f`, "grep-P"},
		{"grep --perl-regexp", `grep --perl-regexp 'foo' f`, "grep-P"},
		{"grep -Eq clean", `grep -Eq 'foo' f`, ""},
		{"grep -qxF clean", `grep -qxF -- "// $marker" f`, ""},

		// 12. date -d
		{"date -d", `date -d yesterday +%s`, "date-d"},
		{"date -ud", `date -ud 'now'`, "date-d"},
		{"date -d attached", `date -d@0`, "date-d"},
		{"date --date", `date --date=yesterday`, "date-d"},
		{"date -u clean", `date -u +%Y`, ""},
		{"date look-alike cmd", `update -d foo`, ""},

		// 13. stat -c
		{"stat -c", `stat -c %s file`, "stat-c"},
		{"stat -c attached", `stat -c%s file`, "stat-c"},
		{"stat --format", `stat --format=%s file`, "stat-c"},
		{"stat --printf", `stat --printf='%s' file`, "stat-c"},
		{"stat -f BSD clean", `stat -f %z file`, ""},
		{"stat look-alike var", `status=pass`, ""},

		// 14. mktemp without template
		{"mktemp bare", `tmp=$(mktemp)`, "mktemp-notemplate"},
		{"mktemp -d", `tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT`, "mktemp-notemplate"},
		{"mktemp -q -d", `tmp=$(mktemp -q -d)`, "mktemp-notemplate"},
		{"mktemp -d -t prefix", `tmp=$(mktemp -d -t foo)`, "mktemp-notemplate"},
		{"mktemp -p GNU", `tmp=$(mktemp -p /tmp foo.XXXXXX)`, "mktemp-notemplate"},
		{"mktemp --directory GNU", `tmp=$(mktemp --directory /tmp/foo.XXXXXX)`, "mktemp-notemplate"},
		{"mktemp too few X", `tmp=$(mktemp -d /tmp/foo.XX)`, "mktemp-notemplate"},
		{"mktemp double-quoted template clean", `tmp=$(mktemp -d "${tmpdir%/}/test.XXXXXX"); trap 'rm -rf "$tmp"' EXIT`, ""},
		{"mktemp single-quoted template clean", `tmp=$(mktemp -d '/tmp/test.XXXXXX')`, ""},
		{"mktemp bare template clean", `tmp=$(mktemp /tmp/test.XXXXXX)`, ""},
		{"mktemp inside echo clean", `echo 'mktemp -d'`, ""},
		{"mktemp look-alike cmd", `my_mktemp -d`, ""},

		// 15. timeout
		{"timeout bare", `timeout 5 cmd`, "timeout-cmd"},
		{"timeout -k", `if timeout -k 1 5 cmd; then echo ok; fi`, "timeout-cmd"},
		{"timeout after env", `env -u GOOS timeout 5 cmd`, "timeout-cmd"},
		{"timeout in cmd subst", `out="$(timeout 5 cmd)"`, "timeout-cmd"},
		{"timeout clean jq string", `bad="$(jq -r 'select(IN("timeout"))' <<< "$p")"`, ""},
		{"timeout clean var assign", `timeout=5`, ""},
		{"timeout clean echo", `echo timeout`, ""},
		{"timeout clean look-alike cmd", `my_timeout 5`, ""},

		// 16. case fallthrough ;& and ;;&
		{"case-fallthrough ;&", `a) x ;&`, "case-fallthrough"},
		{"case-fallthrough ;;&", `a) x ;;&`, "case-fallthrough"},
		{"case-fallthrough in double quotes", `x="$(case $v in a) echo a ;& esac)"`, "case-fallthrough"},
		{"case-fallthrough clean ;;", `a) x ;;`, ""},
		{"case-fallthrough clean ampersand", `x & y`, ""},
		{"case-fallthrough clean single-quoted", `echo ';;&'`, ""},
		{"case-fallthrough clean comment", `# a) x ;&`, ""},

		// 17. pipe stderr |&
		{"pipe-stderr bare", `a |& b`, "pipe-stderr"},
		{"pipe-stderr attached", `a|&b`, "pipe-stderr"},
		{"pipe-stderr in double quotes", `x="$(a |& b)"`, "pipe-stderr"},
		{"pipe-stderr clean pipe background", `a | b &`, ""},
		{"pipe-stderr clean or", `a || b`, ""},
		{"pipe-stderr clean single-quoted", `echo '|&'`, ""},
		{"pipe-stderr clean comment", `# a |& b`, ""},

		// 18. declare/local/typeset -l or -u
		{"declare-case declare -l", `declare -l x`, "declare-case"},
		{"declare-case local -u", `local -u x=1`, "declare-case"},
		{"declare-case typeset -rl", `typeset -rl x`, "declare-case"},
		{"declare-case separate flags", `declare -r -u x`, "declare-case"},
		{"declare-case in double quotes", `x="$(declare -l x)"`, "declare-case"},
		{"declare-case clean declare -r", `declare -r x`, ""},
		{"declare-case clean local -a", `local -a x`, ""},
		{"declare-case clean -x uppercase name", `declare -x LU=1`, ""},
		{"declare-case clean single-quoted", `echo 'declare -l x'`, ""},
		{"declare-case clean comment", `# declare -l x`, ""},

		// 19. negative array subscript
		{"negative-subscript expansion", `echo "${a[-1]}"`, "negative-subscript"},
		{"negative-subscript assignment", `a[-1]=x`, "negative-subscript"},
		{"negative-subscript unset quoted", `unset 'a[-1]'`, "negative-subscript"},
		{"negative-subscript clean zero", `echo "${a[0]}"`, ""},
		{"negative-subscript clean variable", `echo "${a[n-1]}"`, ""},
		{"negative-subscript clean default", `echo "${x:-1}"`, ""},
		{"negative-subscript clean default spaced", `echo "${x: -1}"`, ""},
		{"negative-subscript clean single-quoted", `echo '${a[-1]}'`, ""},
		{"negative-subscript clean comment", `# ${a[-1]}`, ""},

		// 20. parameter transformation ${x@Q} and friends
		{"param-transform Q", `"${x@Q}"`, "param-transform"},
		{"param-transform array Q", `"${arr[@]@Q}"`, "param-transform"},
		{"param-transform U", `${x@U}`, "param-transform"},
		{"param-transform all operators", `"${x@E}${x@P}${x@A}${x@a}${x@u}${x@L}${x@K}"`, "param-transform"},
		{"param-transform clean indirect prefix", `${!pre@}`, ""},
		{"param-transform clean guarded array", `echo ${arr[@]+"${arr[@]}"}`, ""},
		{"param-transform clean positional", `"$@"`, ""},
		{"param-transform clean at sign", `user@host`, ""},
		{"param-transform clean single-quoted", `echo '${x@Q}'`, ""},
		{"param-transform clean comment", `# ${x@Q}`, ""},

		// Multi-line single-quoted body (e.g. jq / awk) skipped, code after scanned.
		{"multiline single quote clean", "jq -r '\n  | timeout\n  | realpath\n' \"$f\"", ""},
		{"multiline single quote then bad", "jq -r '\n  | timeout\n' \"$f\"\ntimeout 5 cmd", "timeout-cmd"},
		// Full-line comments ignored.
		{"comment line ignored", "# timeout 5; mktemp -d; readlink -f; \"${arr[@]}\"", ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			findings := checkPortabilityScript("test.sh", c.script)
			if c.wantRule == "" {
				if len(findings) != 0 {
					t.Errorf("got unexpected findings %v for:\n%s", findings, c.script)
				}
				return
			}
			if len(findings) == 0 {
				t.Fatalf("got no findings, want rule %q for:\n%s", c.wantRule, c.script)
			}
			joined := strings.Join(findings, "\n")
			if !strings.Contains(joined, c.wantRule) {
				t.Errorf("findings %q do not mention rule %q", joined, c.wantRule)
			}
		})
	}
}

// TestPortabilityHeredoc checks that heredoc bodies are tracked: an apostrophe
// in a body cannot mask the lines after it, quoted bodies are literal,
// unquoted bodies are still expanded, and unparseable heredocs are reported
// instead of skipped silently.
func TestPortabilityHeredoc(t *testing.T) {
	cases := []struct {
		name   string
		script string
		want   []string
	}{
		{
			"apostrophe in unquoted body does not mask later lines",
			"cat <<MSG\nit's fine\nMSG\nmapfile -t x < f",
			[]string{"test.sh:4: non-portable construct (mapfile): mapfile -t x < f"},
		},
		{
			"expansion in unquoted body is checked",
			"cat <<MSG\nx=\"${v,,}\"\nMSG\necho ok",
			[]string{`test.sh:2: non-portable construct (case-mod): x="${v,,}"`},
		},
		{
			"single-quoted end word makes the body literal",
			"cat <<'MSG'\nx=\"${v,,}\"\nMSG\necho ok",
			nil,
		},
		{
			"double-quoted end word makes the body literal",
			"cat <<\"MSG\"\nmapfile -t x < f\nMSG\necho ok",
			nil,
		},
		{
			"escaped end word makes the body literal",
			"cat <<\\MSG\nmapfile -t x < f\nMSG\necho ok",
			nil,
		},
		{
			"tab-stripped end line",
			"cat <<-MSG\n\tbody\n\tMSG\nmapfile -t x < f",
			[]string{"test.sh:4: non-portable construct (mapfile): mapfile -t x < f"},
		},
		{
			"here-string is not a heredoc",
			"cat <<< \"it's\"\nmapfile -t x < f",
			[]string{"test.sh:2: non-portable construct (mapfile): mapfile -t x < f"},
		},
		{
			"end word must match the whole line",
			"cat <<'MSG'\nMSG2\nrealpath .\n MSG\nMSG\nmapfile -t x < f",
			[]string{"test.sh:6: non-portable construct (mapfile): mapfile -t x < f"},
		},
		{
			"unterminated heredoc reported on the start line",
			"cat <<MSG\nit's fine",
			[]string{"test.sh:1: unterminated heredoc MSG"},
		},
		{
			"two heredocs on one line",
			"cat <<A <<B\nmapfile -t x < f\nA\nrealpath .\nB",
			[]string{"test.sh:1: two heredocs on one line: cat <<A <<B"},
		},
		{
			"empty body",
			"cat <<MSG\nMSG\nmapfile -t x < f",
			[]string{"test.sh:3: non-portable construct (mapfile): mapfile -t x < f"},
		},
		{
			// A multi-line single-quoted jq argument closes on the heredoc line:
			// the quote state to restore is the one at the end of that line.
			"quote state restored from the end of the heredoc line",
			"jq -r '\n  .x\n' <<EOF\n{}\nEOF\nmapfile -t x < f\necho \"it's done\"",
			[]string{"test.sh:6: non-portable construct (mapfile): mapfile -t x < f"},
		},
		{
			// <<- strips leading tabs only: a space-indented EOF is body text.
			"space-indented end word under <<- is body text",
			"cat <<-EOF\n EOF\n\tit's\n\tEOF\nmapfile -t y < f\necho \"it's done\"",
			[]string{"test.sh:5: non-portable construct (mapfile): mapfile -t y < f"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := checkPortabilityScript("test.sh", c.script)
			if !slices.Equal(got, c.want) {
				t.Fatalf("findings mismatch\n got: %q\nwant: %q", got, c.want)
			}
		})
	}
}

// TestPortabilityCommandSubstParens checks findHeredocs' paren bookkeeping for a
// command substitution that starts inside a double-quoted string: a `<<` in the
// substitution is shell code (a heredoc), a `<<` in the plain string is text, and
// the frame returns to the string only at the `)` that closes the substitution.
// A clean row that opens no heredoc must still report the line after it, and a
// broken row that misses the heredoc must not mask the lines after its body.
func TestPortabilityCommandSubstParens(t *testing.T) {
	cases := []struct {
		name   string
		script string
		want   []string
	}{
		{
			// N2: the frame pop returns to the double-quoted string, so the <<
			// after the substitution is text and no heredoc opens.
			"closed substitution with heredoc-like text stays text",
			"echo \"$(date) <<EOF\"\nmapfile -t x < f",
			[]string{"test.sh:2: non-portable construct (mapfile): mapfile -t x < f"},
		},
		{
			// Closed context with bare parens: both `(` count and both `)`
			// close, then the frame returns to the string.
			"closed substitution with bare parens stays text",
			"echo \"$( (x) ) <<EOF\"\nmapfile -t x < f",
			[]string{"test.sh:2: non-portable construct (mapfile): mapfile -t x < f"},
		},
		{
			// The basic shape: a heredoc inside "$(...)" is shell code.
			"heredoc inside command substitution in double quotes",
			"x=\"$(cat <<EOF\nit's\nEOF\n)\"\nmapfile -t y < f\necho \"it's done\"",
			[]string{"test.sh:5: non-portable construct (mapfile): mapfile -t y < f"},
		},
		{
			// N3: a bare `(` inside the substitution is counted, so the first
			// `)` does not pop the frame and the heredoc is found.
			"bare paren inside the substitution is counted",
			"x=\"$( (cd /) ; cat <<EOF\nit's\nEOF\n)\"\nmapfile -t y < f\necho \"it's done\"",
			[]string{"test.sh:5: non-portable construct (mapfile): mapfile -t y < f"},
		},
		{
			// N4: a nested `$(` inside the substitution is counted too.
			"nested command substitution is counted",
			"x=\"$(echo $(date); cat <<EOF\nit's\nEOF\n)\"\nmapfile -t y < f\necho \"it's done\"",
			[]string{"test.sh:5: non-portable construct (mapfile): mapfile -t y < f"},
		},
		{
			// A `)` inside a nested double-quoted string does not pop the frame.
			"a ) in nested double quotes does not pop the frame",
			"x=\"$(echo \")\"; cat <<EOF\nit's\nEOF\n)\"\nmapfile -t y < f\necho \"it's done\"",
			[]string{"test.sh:5: non-portable construct (mapfile): mapfile -t y < f"},
		},
		{
			// A command substitution outside double quotes opens a heredoc too.
			"plain command substitution opens the heredoc",
			"x=$(cat <<EOF\nit's\nEOF\n)\nmapfile -t y < f\necho \"it's done\"",
			[]string{"test.sh:5: non-portable construct (mapfile): mapfile -t y < f"},
		},
		{
			// A << directly in a double-quoted string is text, not a heredoc
			// (the shape of collect.sh:282).
			"double-quoted << is text",
			"echo \"reason<<$delim\"\nmapfile -t x < f",
			[]string{"test.sh:2: non-portable construct (mapfile): mapfile -t x < f"},
		},
		{
			// A literal <<EOF inside double quotes stays text.
			"literal <<EOF inside double quotes is text",
			"echo \"<<EOF\"\nmapfile -t x < f",
			[]string{"test.sh:2: non-portable construct (mapfile): mapfile -t x < f"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := checkPortabilityScript("test.sh", c.script)
			if !slices.Equal(got, c.want) {
				t.Fatalf("findings mismatch\n got: %q\nwant: %q", got, c.want)
			}
		})
	}
}

// TestPortabilityAllowList checks that `# portable-ok: <reason>` excuses a
// safe line while malformed, look-alike, quoted or stale comments fail closed.
func TestPortabilityAllowList(t *testing.T) {
	cases := []struct {
		name     string   // subtest description
		script   string   // shell snippet to scan
		wantSubs []string // every expected substring in findings, or nil when clean
	}{
		{"valid allow-list comment", `for m in "${muts[@]}"; do # portable-ok: muts literal above is non-empty`, nil},
		{"valid allow-list after # param", `jq -s '.' "${reports[@]}" > "$f" # portable-ok: guarded by #reports[@] > 0`, nil},
		{"malformed empty reason", `for m in "${muts[@]}"; do # portable-ok:`, []string{"malformed portable-ok", "empty-array-expand"}},
		{"malformed spaces-only reason", `for m in "${muts[@]}"; do # portable-ok:   `, []string{"malformed portable-ok", "empty-array-expand"}},
		{"malformed missing colon", `for m in "${muts[@]}"; do # portable-ok safe`, []string{"malformed portable-ok", "empty-array-expand"}},
		{"malformed bare tag", `for m in "${muts[@]}"; do # portable-ok`, []string{"malformed portable-ok", "empty-array-expand"}},
		{"look-alike underscore does not excuse", `for m in "${muts[@]}"; do # portable_ok: safe`, []string{"empty-array-expand"}},
		{"look-alike suffix does not excuse", `for m in "${muts[@]}"; do # portable-ok-ish: safe`, []string{"empty-array-expand"}},
		{"look-alike prefix does not excuse", `for m in "${muts[@]}"; do # not-portable-ok: safe`, []string{"empty-array-expand"}},
		{"quoted fake comment does not excuse", `echo "# portable-ok: fake"; timeout 5 cmd`, []string{"timeout-cmd"}},
		{"stale allow-list on clean line", `echo ok # portable-ok: no longer needed`, []string{"stale portable-ok"}},
		{"stale allow-list on comment-only line", `# portable-ok: nothing here`, []string{"stale portable-ok"}},
		{"unclosed single quote fails closed", "echo 'unterminated", []string{"unclosed single quote"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			findings := checkPortabilityScript("test.sh", c.script)
			if len(c.wantSubs) == 0 {
				if len(findings) != 0 {
					t.Errorf("got unexpected findings %v", findings)
				}
				return
			}
			if len(findings) == 0 {
				t.Fatalf("got no findings, want substrings %v", c.wantSubs)
			}
			joined := strings.Join(findings, "\n")
			for _, sub := range c.wantSubs {
				if !strings.Contains(joined, sub) {
					t.Errorf("findings %q do not contain %q", joined, sub)
				}
			}
		})
	}
}
