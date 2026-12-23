package plugin

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Hidden stands in for a value that looks secret.
const Hidden = "[hidden]"

const (
	maxLine = 64 << 10 // of one line, what is looked at
	maxShow = 4000     // and what is shown, in characters

	// Words in the name of a secret setting, such as DB_PASSWORD or X-Api-Key.
	secretWord = `(?:passw(?:or[dt])?d?|\bpass\b|\bpw\b|passphrase|passcode|[_.-]pass|pwd|secret|token|api[-_ ]?key|(?:access|private|encryption|client|auth|account|master|shared|signing|session|license|app)[-_ ]?key|credential|authcookie|webhook)`
	// A value: quoted, in quotes inside a quoted text, a list, or up to the next space.
	secretValue = `(\\"(?:[^"\\]|\\[^"])*\\"|"(?:\\.|[^"\\])*"?|'[^']*'?|\[[^\]]*\]?|\S+)`
	// What people call a secret in a sentence.
	secretName = `\b(?:password|passwd|passphrase|passcode|token|secret|credentials?|api[ -]?key|otp|pin|(?:set-?up|pairing|verification|one[- ]time|recovery|backup|login|sign-?in|activation|confirmation|invite|invitation|device|claim|access|auth\w*|security|unlock|reset|admin) (?:codes?|key|pin))\b`
)

var (
	ansi = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?|\x1b[@-Z\\-_]`)

	// In each of these the last group is the value. They run in this order.
	secretRules = []*regexp.Regexp{
		// Tokens with a known shape.
		regexp.MustCompile(`(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_\w{20,}|glpat-[\w-]{16,}|xox[a-z]-[\w-]{10,}|\bsk-[\w-]{20,}|\bAKIA[0-9A-Z]{16}|\bAIza[\w-]{30,}|\bprocyon_[\w-]{8,}|\btskey-[\w-]{10,}|\bhf_\w{20,}|\beyJ[\w-]{8,}\.[\w-]{8,}(?:\.[\w-]*)?|\b\d{8,10}:AA[\w-]{30,}|otpauth://\S+)`),
		regexp.MustCompile(`(PVEAPIToken[=: ]\S+)`),
		regexp.MustCompile(`(?i)(?:/api/webhooks/|hooks\.slack\.com/services/)(\S+)`),
		// Logins in addresses. addressRule has the ones with a name.
		regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://([^\s/:@"']{16,})@`),
		regexp.MustCompile(`(?i)[?&;][\w.-]*(?:` + secretWord + `|key|sig|signature|code|auth|pass|session|sid|otp)=([^&\s"'#]+)`),
		// Headers.
		regexp.MustCompile(`(?i)\b(?:cookie|authorization)\\?["']?\s*[:=]\s*(\\"(?:[^"\\]|\\[^"])*\\"|"(?:\\.|[^"\\])*"|'[^']*'|[^\s"'\\].*)`),
		regexp.MustCompile(`(?i)\bbearer\s+([\w.~+/=:-]{8,})`),
		// {"name": "DB_PASSWORD", "value": "x"}
		regexp.MustCompile(`(?i)` + secretWord + `[\w.-]*\\?["']?\s*,\s*\\?["']?value\\?["']?\s*[:=]\s*` + secretValue),
		// --password x
		regexp.MustCompile(`(?i)(?:^|\s)--?[\w-]*` + secretWord + `[\w-]*\s+` + secretValue),
		// A passphrase or a list of codes can have spaces.
		regexp.MustCompile(`(?i)(?:passphrase|\bcodes?\b)(?: is)?\s*[:=]\s+(.+)`),
	}
	// These also look at the name and the value before they hide it.
	addressRule = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s/:@"']*:([^\s@"']+)@`)
	port        = regexp.MustCompile(`^\d+/`)
	settingRule = regexp.MustCompile(`(?i)([\w.-]*` + secretWord + `[\w.-]*)(?:\\?["'])?\]?\s*(?::=|=>|[:=])\s*` + secretValue)
	proseRules  = []*regexp.Regexp{
		regexp.MustCompile(`(?i)` + secretName + `([^:=]{0,80})[:=]\s*` + secretValue),
		regexp.MustCompile(`(?i)` + secretName + `([^:=]{0,40}?)\bis\s+` + secretValue),
	}
	// "API key abc123" and "password set to abc123"
	besideRule = regexp.MustCompile(`(?i)` + secretName + `\s+(?:(?:is |was )?(?:now |re)?set to\s+)?["']?([^\s"'/:=]{6,})`)

	// "The password is:" with the value on the next line.
	announces = regexp.MustCompile(`(?i)` + secretName + `[^:=]{0,80}[:=]\s*$`)
	// What logs put in front of a program's own text.
	prefix = regexp.MustCompile(`^(?:[\w.-]+\s+\| ?|[A-Z][a-z]{2} [ \d]\d \d\d:\d\d:\d\d \S+ [^\s:]+: |\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3} (?:\[[^\]]*\] )?(?:(?:ERR|WARN): )?)`)

	pemBegin = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----(.*)`)
	pemEnd   = regexp.MustCompile(`-----END [A-Z ]*PRIVATE KEY-----`)
	base64ed = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,2}$`)
	hexed    = regexp.MustCompile(`^[0-9a-fA-F]+$`)
	wordless = regexp.MustCompile(`^[\s\W_]*$`)
	number   = regexp.MustCompile(`^["']?[\d.,]+["']?[,;)}\]]*$`)
	nothing  = regexp.MustCompile(`(?i)^(?:null|nil|none|undefined|true|false|yes|no|""|''|\\"\\"|\*+|x{3,}|<[a-z_ -]+>)?[,;.)}\]]*$`)
	ordinary = regexp.MustCompile(`(?i)^(?:not|now|no|is|was|has|been|being|a|an|the|to|in|on|for|of|by|from|and|or|too|only|set|unset|empty|missing|invalid|valid|wrong|incorrect|correct|required|optional|expired|expiring|disabled|enabled|revoked|refused|rejected|denied|accepted|ok|error|failed|unknown|deprecated|stored|hidden|changed|updated|created|generated|short|long|weak|connection|context|timeout|timed|dial|cannot|can't|permission|unauthorized|forbidden|unable|bad|unexpected|could|couldn't|does|must|should|eof)[,;.:!)]*$`)
)

// redactor hides secrets in the lines of one log. Some secrets take more than
// one line, so it sees the lines in order.
type redactor struct {
	known  []string // secrets the controller itself knows
	hidden int
	inKey  int  // lines left that may belong to a private key
	next   bool // the line before announced a secret
}

func (r *redactor) hide(s string, from, to int) string {
	r.hidden++
	return s[:from] + Hidden + s[to:]
}

// each replaces the value in every match for which secret returns true.
func (r *redactor) each(re *regexp.Regexp, s string, secret func(m []string) bool) string {
	var b strings.Builder
	last := 0
	for _, at := range re.FindAllStringSubmatchIndex(s, -1) {
		m := make([]string, len(at)/2)
		for i := range m {
			if at[2*i] >= 0 {
				m[i] = s[at[2*i]:at[2*i+1]]
			}
		}
		v := m[len(m)-1]
		if v == "" || strings.HasPrefix(v, Hidden) || !secret(m) {
			continue
		}
		b.WriteString(s[last:at[len(at)-2]])
		b.WriteString(Hidden)
		last = at[len(at)-1]
		r.hidden++
	}
	return b.String() + s[last:]
}

func always([]string) bool { return true }

func (r *redactor) line(s string) string {
	head := prefix.FindString(s)
	body := strings.TrimSpace(s[len(head):])

	if at := pemBegin.FindStringSubmatchIndex(s); at != nil {
		if !pemEnd.MatchString(s) {
			r.inKey = 200
		}
		return r.hide(s, at[2], len(s))
	}
	if r.inKey > 0 {
		r.inKey--
		if pemEnd.MatchString(s) {
			r.inKey = 0
			return s
		}
		if base64ed.MatchString(body) {
			return r.hide(s, len(head), len(s))
		}
	}
	// A line of a key whose beginning is further up. Checksums stay.
	if len(body) >= 60 && base64ed.MatchString(body) && !hexed.MatchString(body) {
		return r.hide(s, len(head), len(s))
	}

	if r.next && !wordless.MatchString(body) {
		r.next = announces.MatchString(body)
		if !r.next {
			return r.hide(s, len(head), len(s))
		}
	}
	for _, k := range r.known {
		if n := strings.Count(s, k); n > 0 {
			s = strings.ReplaceAll(s, k, Hidden)
			r.hidden += n
		}
	}
	s = r.each(addressRule, s, func(m []string) bool { return !port.MatchString(m[1]) })
	for _, re := range secretRules {
		s = r.each(re, s, always)
	}
	s = r.each(settingRule, s, func(m []string) bool {
		name, v := m[1], m[2]
		switch {
		case nothing.MatchString(v):
			return false
		case strings.Contains(strings.ToLower(name), "tokens") && number.MatchString(v): // a count
			return false
		case name == "PWD" && strings.HasPrefix(v, "/"): // the folder, in every line from sudo
			return false
		case strings.HasSuffix(m[0], ": "+v) && ordinary.MatchString(v): // "token: connection refused"
			return false
		}
		return true
	})
	s = r.each(besideRule, s, func(m []string) bool {
		return strings.ContainsAny(m[1], "0123456789") && strings.ContainsFunc(m[1], unicode.IsLetter)
	})
	for i, re := range proseRules {
		s = r.each(re, s, func(m []string) bool {
			between, v := m[1], m[2]
			if nothing.MatchString(v) || ordinary.MatchString(v) {
				return false
			}
			// Right after the word it is surely the value. Further on, or after
			// "is", it can also be the rest of a sentence.
			if i == 0 && strings.TrimSpace(between) == "" {
				return true
			}
			return looksMade(v) || strings.HasSuffix(strings.TrimSpace(s), v)
		})
	}
	if announces.MatchString(strings.TrimSpace(s)) {
		r.next = true
	}
	return s
}

// looksMade reports whether v looks generated instead of like a word.
func looksMade(v string) bool {
	for i, c := range strings.Trim(v, `"'.,;:()`) {
		if unicode.IsDigit(c) || i > 0 && unicode.IsUpper(c) || strings.ContainsRune("!@#$%^&*+/=_", c) {
			return true
		}
	}
	return false
}

// plain takes out colors, control characters and invisible characters, which
// could also split up a word that marks a secret.
func plain(s string) string {
	if len(s) > maxLine {
		s = s[:maxLine]
	}
	s = ansi.ReplaceAllString(strings.ToValidUTF8(s, "\uFFFD"), "")
	return strings.TrimRight(strings.Map(func(c rune) rune {
		switch {
		case c == '\t':
			return c
		case c == '\r', c == '\n', c == '\u2028', c == '\u2029':
			return ' '
		case unicode.IsControl(c), unicode.Is(unicode.Cf, c):
			return -1
		}
		return c
	}, s), " ")
}

var (
	saysLevel = regexp.MustCompile(`(?i)\b(?:level|lvl|severity)\\?["']?\s*[=:]\s*\\?["']?([a-z]+)`)
	marks     = regexp.MustCompile(`(?:^|[\s\[(|])(TRACE|DEBUG|DBG|INFO|INF|NOTICE|WARN|WRN|WARNING|ERROR|ERR|FATAL|FTL|CRITICAL|CRIT|PANIC|EMERG|ALERT)(?:[\s\]):|]|$)`)
	badWords  = regexp.MustCompile(`(?i)\b(?:error|fatal|panic|critical|exception|failed|failure|segfault|traceback|out of memory|i/o error)\b`)
	warnWords = regexp.MustCompile(`(?i)\b(?:warn|warning|deprecated|unhealthy)\b`)
	fine      = regexp.MustCompile(`(?i)\b(?:(?:no|0|without) (?:error|failed|failure)|(?:error|failed|failure)["']?\s*[=:]\s*["']?(?:0|nil|null|none|false|""|''|<nil>))\b`)
)

func levelOf(s string) string {
	word := ""
	if m := saysLevel.FindStringSubmatch(s); m != nil {
		word = m[1]
	} else if m := marks.FindStringSubmatch(s); m != nil {
		word = m[1]
	}
	switch strings.ToLower(word) {
	case "error", "err", "fatal", "ftl", "critical", "crit", "panic", "emerg", "alert":
		return LogError
	case "warn", "wrn", "warning":
		return LogWarn
	case "trace", "debug", "dbg", "info", "inf", "notice", "information", "verbose":
		return ""
	}
	switch s = fine.ReplaceAllString(s, ""); {
	case badWords.MatchString(s):
		return LogError
	case warnWords.MatchString(s):
		return LogWarn
	}
	return ""
}

// Clean makes a page fit to show: it hides secrets, finds the level of each
// line and applies the query. The filter runs after secrets are hidden, so
// searching can't be used to guess them. known are secrets to hide wherever
// they appear.
func (p *LogPage) Clean(q LogQuery, known []string) {
	r := &redactor{}
	for _, k := range known {
		if len(k) >= 6 {
			r.known = append(r.known, k)
		}
	}
	text := strings.ToLower(q.Text)
	hidden := make([]int, 0, len(p.Lines))
	out := make([]LogLine, 0, len(p.Lines))
	for _, l := range p.Lines {
		before := r.hidden
		l.Text = r.line(plain(l.Text))
		if !l.leveled {
			l.Level = levelOf(l.Text)
		}
		if !strings.Contains(strings.ToLower(l.Text), text) {
			continue
		}
		// A system that filters by level knows it better than its text shows.
		if !p.filtered && (q.Level == LogError && l.Level != LogError || q.Level == LogWarn && l.Level == "") {
			continue
		}
		if utf8.RuneCountInString(l.Text) > maxShow {
			l.Text = string([]rune(l.Text)[:maxShow]) + "… (line cut)"
		}
		out, hidden = append(out, l), append(hidden, r.hidden-before)
	}
	if !p.filtered && (q.Level != "" || q.Text != "") {
		p.Searched = len(p.Lines)
	}
	from := max(0, len(out)-q.Lines)
	p.Lines, p.Hidden = out[from:], 0
	for _, n := range hidden[from:] {
		p.Hidden += n
	}
	if p.Notes == nil {
		p.Notes = []string{}
	}
}
