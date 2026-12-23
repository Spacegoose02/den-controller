package plugin

import (
	"strings"
	"testing"
)

func clean(q LogQuery, known []string, lines ...string) *LogPage {
	p := &LogPage{}
	for _, l := range lines {
		p.Lines = append(p.Lines, LogLine{Text: l})
	}
	if q.Lines == 0 {
		q.Lines = 100
	}
	p.Clean(q, known)
	return p
}

func text(p *LogPage) string {
	var s []string
	for _, l := range p.Lines {
		s = append(s, l.Text)
	}
	return strings.Join(s, "\n")
}

// Each S3cret is a made-up secret that must not get through.
func TestHidesSecrets(t *testing.T) {
	for _, l := range []string{
		"2026/12/23 10:00:00 First start. Open the controller in a browser and enter this setup code: S3cret-ABCD-EFGH",
		"den-controller-1  | 2026/12/23 10:00:00 enter this setup code: S3cret ABCD S3cret",
		"A temporary password is provided for this session: S3cret",
		"The WebUI administrator password was not set. Password: S3cret",
		"Your password is S3cret and it can be changed",
		"The admin password is: S3cret",
		"DB_PASSWORD=S3cret", "MYSQL_ROOT_PASSWORD='S3cret with S3cret'", "PGPASSWORD: S3cret", "DB_PASS=S3cret",
		`{"level":"info","password":"S3cret \"and\" S3cret","user":"bob"}`,
		`msg="login {\"api_key\":\"S3cret\",\"x\":1}"`,
		`{"credentials":{"user":"S3cret","key":"S3cret"}}`,
		`{"name":"DB_PASSWORD","value":"S3cret"}`,
		"tokens: [S3cret, S3cret]",
		"GET /api?apikey=S3cret&x=1 HTTP/1.1", "GET /x?a=1&key=S3cret", "wss://h/ws?access_token=S3cret",
		"X-Api-Key: S3cret", "Authorization: Basic S3cretS3cret==", "authorization: Digest username=x, response=S3cret",
		`{"headers":{"Authorization":"Bearer S3cretS3cret","Host":"x"}}`, "token: Bearer S3cretS3cret",
		"Cookie: a=S3cret; b=S3cret", "Set-Cookie: sid=S3cret; Path=/",
		"postgres://app:S3cret@db:5432/x", "https://S3cretS3cretS3cret@example.com/x",
		"run --password S3cret --user x", "PVEAPIToken=den@pve!x=S3cret",
		"passphrase: correct S3cret battery S3cret", "recovery codes: S3cret S3cret",
		"\x1b[31mpass\x1b[0mword\x1b[1m=\x1b[32mS3cret\x1b[0m", "pass\u200bword=S3cret",
		"Dec 23 10:00:00 pve app[12]: secret=S3cret",
		"client_secret => S3cret", "user=bob pass=S3cret", "Passwort: S3cret", "pw=S3cret", "mongodb://u:S3c/S3cret@h/x", "redis://:S3cret@h:6379/0",
		"Generated API key S3cret99", "root password set to S3cret", "New password for 'admin' is S3cret.", "{Password:S3cret User:bob}", "jwt_token := S3cret", "PIN: S3cret",
		"error: token S3cret-known-to-us was refused",
	} {
		p := clean(LogQuery{}, []string{"S3cret-known-to-us"}, l)
		if s := text(p); strings.Contains(s, "S3cret") || !strings.Contains(s, Hidden) || p.Hidden == 0 {
			t.Errorf("%q became %q, %d hidden", l, s, p.Hidden)
		}
	}
	// Built from parts, so that this file doesn't look like it leaks tokens.
	for _, l := range []string{"gh" + "p_" + strings.Repeat("a1", 18), "ey" + "J" + strings.Repeat("a", 20) + ".eyJ" + strings.Repeat("b", 20) + ".sig", "procyon" + "_abcdef0123456789", "AK" + "IA" + strings.Repeat("Q", 16), strings.Repeat("aB3+", 16)} {
		if s := text(clean(LogQuery{}, nil, "using "+l)); len(l) != 64 && strings.Contains(s, l) {
			t.Errorf("%q got through", l)
		}
	}
	if s := text(clean(LogQuery{}, nil, strings.Repeat("aB3+", 16))); s != Hidden {
		t.Errorf("a line of a key got through: %s", s)
	}
}

func TestHidesAcrossLines(t *testing.T) {
	key := strings.Repeat("Ab1/", 16)
	for _, ls := range [][]string{
		{"Please use the following password to proceed to installation:", "", "S3cret", "", "This may also be found"},
		{"app-1  | Setup code:", "app-1  | ", "app-1  | S3cret", "app-1  | This may also be found"},
		{"-----BEGIN RSA PRIVATE KEY-----", key, "S3cretAbc=", "-----END RSA PRIVATE KEY-----", "This may also be found"},
	} {
		s := text(clean(LogQuery{}, nil, ls...))
		if strings.Contains(s, "S3cret") || strings.Contains(s, key) || !strings.HasSuffix(s, "This may also be found") {
			t.Errorf("%q", s)
		}
	}
}

func TestKeepsOrdinaryLines(t *testing.T) {
	for _, l := range []string{
		"Dec 23 10:00:01 tower sudo: bob : TTY=pts/0 ; PWD=/home/bob ; USER=root ; COMMAND=/bin/ls",
		"Failed password for root from 192.0.2.4 port 22 ssh2",
		"Dec 23 10:00:01 tower sshd[12]: Accepted publickey for root from 192.0.2.4 port 22 ssh2",
		"level=info msg=\"server listening\" addr=:8080", "tokens=512 max_tokens: 4096", "password=null token: \"\"",
		"the token is expired", "error refreshing token: connection refused", "http://192.0.2.1:80/x@y", "password authentication failed for user \"app\"", "compass: north",
		"token is malformed: token contains an invalid number of segments", "your password is required", "exit code 137", "http://192.0.2.1:80/a?page=2",
		"sha256:" + strings.Repeat("0a", 32), strings.Repeat("0a", 32), "mounted /dev/sda1 at /mnt/disk1", "monkey: banana", "2026-12-23 10:00:00 keyboard=us",
	} {
		if s := text(clean(LogQuery{}, nil, l)); s != l {
			t.Errorf("%q became %q", l, s)
		}
	}
}

func TestLogLevelsAndFilter(t *testing.T) {
	for l, want := range map[string]string{
		"ERROR: disk gone": LogError, "level=warn msg=failed": LogWarn, `{"level":"info","msg":"0 failed"}`: "", "[INFO] no error": "",
		"INFO retry after error": "", "task failed": LogError, "error=nil done": "", "GET /errors 200": "", "x is deprecated": LogWarn, "all good": "", "0 failed, 3 passed": "",
	} {
		if got := levelOf(l); got != want {
			t.Errorf("%q: %q", l, got)
		}
	}
	ls := []string{"one", "WARN two", "ERROR Three", "password=hunter2", "ERROR four"}
	p := clean(LogQuery{Level: LogWarn, Lines: 2}, nil, ls...)
	if text(p) != "ERROR Three\nERROR four" || p.Searched != 5 || p.Hidden != 0 {
		t.Errorf("%+v", p)
	}
	if p := clean(LogQuery{Text: "THREE"}, nil, ls...); text(p) != "ERROR Three" {
		t.Errorf("%+v", p)
	}
	if p := clean(LogQuery{Text: "hunter"}, nil, ls...); len(p.Lines) != 0 {
		t.Error("searching finds hidden values")
	}
}

func FuzzClean(f *testing.F) {
	f.Add("password: x\ny", "x")
	f.Add("-----BEGIN PRIVATE KEY-----\nabc", "\xff\x1b[")
	f.Fuzz(func(t *testing.T, a, q string) {
		clean(LogQuery{Text: q, Lines: 3}, []string{"longenough"}, strings.Split(a, "\n")...)
	})
}
