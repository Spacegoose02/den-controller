package plugin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

func init() { Register(Printer) }

// Printer is any network printer that speaks IPP. Looking needs no
// credential: printers tell everyone on the network their state.
var Printer = Kind{
	ID: "printer", Name: "Printer", Example: "https://192.168.1.40:631",
	Setup: []string{
		"Find the printer's address on its own screen, under network or Wi-Fi settings, or in your router.",
		"Try https://<address>:631 first. If the printer doesn't answer there, use http://<address>:631.",
		"If neither works, open the printer's own page in a browser and turn on IPP or AirPrint.",
	},
	Fields: []Field{},
	Control: &Control{
		Can: "cancel print jobs and, where the printer supports it, pause it or make it blink or beep",
		Setup: []string{
			"Printers don't use a password for this, only a name.",
			"Some printers cancel only jobs that were sent under the same name. If you want that to work, enter the user name of the computer you print from.",
		},
		Fields: []Field{{Name: "user", Label: "Name to use", Help: "The printer may show this name"}},
		Check:  printerCheck,
		Act:    printerAct,
	},
	ReadOnly: func(context.Context, *Client) error { return nil }, // there is no credential
	Fetch:    printerFetch,
	Updates: func(context.Context, *Client, bool) (*Updates, error) {
		u := &Updates{}
		u.note("Printers don't say whether there is newer firmware. Look on the printer's own page.")
		return u, nil
	},
}

func printerInfo(ctx context.Context, c *Client) (ippGroup, error) {
	groups, err := ipp(ctx, c, ippGetPrinter, "", ippAttr{ippKeyword, "requested-attributes", []any{
		"printer-name", "printer-info", "printer-make-and-model", "printer-state", "printer-state-reasons", "printer-state-message",
		"printer-is-accepting-jobs", "printer-up-time", "queued-job-count", "operations-supported", "printer-firmware-string-version",
		"marker-names", "marker-types", "marker-levels", "marker-low-levels", "marker-high-levels", "printer-supply", "printer-supply-description",
	}})
	if err != nil {
		return ippGroup{}, err
	}
	for _, g := range groups {
		if g.tag == ippTagPrinter && g.int("printer-state") != 0 {
			return g, nil
		}
	}
	return ippGroup{}, errNotIPP
}

func printerFetch(ctx context.Context, c *Client) (*Snapshot, error) {
	p, err := printerInfo(ctx, c)
	if err != nil {
		return nil, err
	}
	able := func(op int, action string) []string {
		if slices.Contains(p.ints("operations-supported"), op) {
			return []string{action}
		}
		return nil
	}
	name := p.text("printer-make-and-model")
	for _, k := range []string{"printer-info", "printer-name"} {
		if name == "" {
			name = p.text(k)
		}
	}
	if name == "" {
		name = "Printer"
	}
	s := &Snapshot{Version: p.text("printer-firmware-string-version")}
	s.Nodes = []Node{{Name: name, Online: true, CPU: -1, Memory: -1, Uptime: int64(max(0, p.int("printer-up-time")))}}

	reasons := p.texts("printer-state-reasons")
	paused := slices.ContainsFunc(reasons, func(r string) bool { return r == "paused" || strings.HasPrefix(r, "paused-") })
	g := Guest{ID: "printer", Name: name, Kind: "printer", State: "running"}
	word := "Ready"
	switch state := p.int("printer-state"); {
	case paused && state != 4:
		word, g.State, g.Actions = "Paused", "stopped", able(ippResume, Start)
	case state == 5:
		word, g.State, g.Actions = "Stopped", "problem", able(ippPause, Stop)
	default:
		if state == 4 {
			word = "Printing"
		}
		g.Actions = able(ippPause, Stop)
	}
	g.Actions = append(g.Actions, able(ippIdentify, Identify)...)
	if g.Detail = p.text("printer-state-message"); g.Detail == "" {
		g.Detail = word
	}
	s.Guests = append(s.Guests, g)

	s.supplies(p)
	s.reasons(reasons, p.int("printer-state") == 5)
	if g.State == "problem" && len(s.Issues) == 0 {
		s.Bad("The printer has stopped: %s", strings.ToLower(g.Detail))
	}
	if v := p.attrs["printer-is-accepting-jobs"]; len(v) > 0 && v[0] == false {
		s.Warn("The printer isn't accepting new jobs")
	}

	jobs, err := ipp(ctx, c, ippGetJobs, "",
		ippAttr{ippInteger, "limit", []any{50}},
		ippAttr{ippKeyword, "requested-attributes", []any{"job-id", "job-name", "job-state", "job-originating-user-name", "job-impressions-completed"}},
		ippAttr{ippKeyword, "which-jobs", []any{"not-completed"}},
		ippAttr{ippBoolean, "my-jobs", []any{false}})
	n := 0
	for _, j := range jobs {
		id, state := j.int("job-id"), j.int("job-state")
		if j.tag != ippTagJob || id <= 0 || state > 6 {
			continue
		}
		n++
		x := Guest{ID: "job/" + strconv.Itoa(id), Name: j.text("job-name"), Kind: "job", State: "waiting", Actions: able(ippCancelJob, Cancel)}
		if x.Name == "" {
			x.Name = fmt.Sprintf("Job %d", id)
		}
		switch state {
		case 4:
			x.State = "paused"
		case 5:
			x.State = "running"
		case 6:
			x.State = "problem"
		}
		if who := j.text("job-originating-user-name"); who != "" {
			x.Detail = "From " + who
		}
		if done := j.int("job-impressions-completed"); done > 0 {
			x.Detail = strings.TrimPrefix(fmt.Sprintf("%s, %d printed", x.Detail, done), ", ")
		}
		s.Guests = append(s.Guests, x)
	}
	n = max(n, p.int("queued-job-count"))
	switch {
	case err != nil && n == 0:
		s.Summary = word + ", queue not shown"
	case n == 0:
		s.Summary = word + ", queue empty"
	case n == 1:
		s.Summary = word + ", 1 job"
	default:
		s.Summary = fmt.Sprintf("%s, %d jobs", word, n)
	}
	return s, nil
}

// supplies reads the ink and toner levels, which printers give in one of two forms.
func (s *Snapshot) supplies(p ippGroup) {
	add := func(name string, waste bool, level, limit int) {
		name = upper(short(name))
		x := Supply{Name: name, Level: float64(level), Waste: waste, State: "ok"}
		if level < 0 {
			x.Level = -1
		}
		switch {
		case level == -3:
			x.Detail = "Some left, the printer doesn't say how much"
			if waste {
				x.Detail = "Has room, the printer doesn't say how much"
			}
		case level < 0:
			x.State, x.Detail = "idle", "The printer doesn't say"
		case waste && level >= limit:
			x.State = "warn"
			s.Warn("%s is %d%% full", name, level)
		case !waste && level == 0:
			x.State = "bad"
			s.Bad("%s is empty", name)
		case !waste && level <= limit:
			x.State = "warn"
			s.Warn("%s is low, %d%% left", name, level)
		}
		s.Supplies = append(s.Supplies, x)
	}
	pick := func(v []int, i, other int) int {
		if i < len(v) && v[i] > 0 && v[i] < 100 {
			return v[i]
		}
		return other
	}
	if levels := p.ints("marker-levels"); len(levels) > 0 {
		names, types := p.texts("marker-names"), p.texts("marker-types")
		low, high := p.ints("marker-low-levels"), p.ints("marker-high-levels")
		for i, n := range levels {
			name, kind := "", ""
			if i < len(types) {
				kind = types[i]
			}
			if i < len(names) {
				name = names[i]
			}
			if name == "" {
				name = cmpName(kind, i)
			}
			if strings.HasPrefix(kind, "waste") {
				add(name, true, n, pick(high, i, 90))
			} else {
				add(name, false, n, pick(low, i, 10))
			}
		}
		return
	}
	names := p.texts("printer-supply-description")
	for i, raw := range p.texts("printer-supply") {
		f := map[string]string{}
		for _, kv := range strings.Split(raw, ";") {
			k, v, _ := strings.Cut(strings.TrimSpace(kv), "=")
			f[strings.ToLower(k)] = v
		}
		level, err := strconv.Atoi(f["level"])
		if err != nil {
			level = -2
		}
		if most, _ := strconv.Atoi(f["maxcapacity"]); level > 0 && most > 0 {
			level = max(1, min(100, int(float64(level)/float64(most)*100)))
		} else if level > 0 && f["unit"] != "percent" {
			level = -3
		}
		name := cmpName(f["type"], i)
		if i < len(names) && names[i] != "" {
			name = names[i]
		}
		if strings.EqualFold(f["class"], "receptacleThatIsFilled") {
			add(name, true, level, 90)
		} else {
			add(name, false, level, 10)
		}
	}
}

func cmpName(kind string, i int) string {
	if kind == "" {
		return fmt.Sprintf("Supply %d", i+1)
	}
	return strings.ReplaceAll(kind, "-", " ")
}

// What the standard's state reasons mean. An empty text is not worth a mention.
var printerReasons = map[string]string{
	"none": "", "paused": "", "moving-to-paused": "", "connecting-to-device": "", "hibernate": "", "resuming": "", "standby": "", "testing": "",
	"media-empty": "Out of paper", "media-needed": "Needs paper", "media-low": "Paper is low", "media-jam": "Paper is jammed",
	"door-open": "A door is open", "cover-open": "A cover is open", "interlock-open": "A cover is open",
	"toner-empty": "Out of toner or ink", "marker-supply-empty": "Out of toner or ink", "toner-low": "Toner or ink is low", "marker-supply-low": "Toner or ink is low",
	"marker-waste-full": "The waste container is full", "marker-waste-almost-full": "The waste container is almost full",
	"developer-empty": "Out of developer", "developer-low": "Developer is low", "opc-near-eol": "The drum is nearly worn out", "opc-life-over": "The drum is worn out",
	"fuser-over-temp": "The fuser is too hot", "fuser-under-temp": "The fuser is too cold",
	"input-tray-missing": "A paper tray is missing", "output-tray-missing": "The output tray is missing",
	"output-area-full": "The output tray is full", "output-area-almost-full": "The output tray is almost full",
	"spool-area-full": "The printer's memory is full", "shutdown": "The printer is shutting down", "timed-out": "The printer's print unit doesn't answer",
}

// reasons turns the printer's own list of troubles into issues.
func (s *Snapshot) reasons(list []string, stopped bool) {
	fromLevels := len(s.Issues) > 0 // the levels already say which ink is low
	seen := map[string]bool{}
	for _, r := range list {
		level := "warn"
		if stopped {
			level = "bad"
		}
		key := r
		for suffix, l := range map[string]string{"-error": "bad", "-warning": "warn", "-report": ""} {
			if k, ok := strings.CutSuffix(r, suffix); ok {
				key, level = k, l
			}
		}
		text, known := printerReasons[key]
		if !known && key != r { // the maker's own words, when it calls them a warning or an error
			text = upper(short(strings.ReplaceAll(key, "-", " ")))
		}
		supply := strings.HasPrefix(key, "toner-") || strings.HasPrefix(key, "marker-")
		if text == "" || level == "" || seen[text] || supply && fromLevels {
			continue
		}
		seen[text] = true
		s.Issues = append(s.Issues, Issue{level, text})
	}
}

func printerCheck(ctx context.Context, c *Client) error {
	p, err := printerInfo(ctx, c)
	if err != nil {
		return err
	}
	for _, op := range []int{ippCancelJob, ippPause, ippIdentify} {
		if slices.Contains(p.ints("operations-supported"), op) {
			return nil
		}
	}
	return errors.New("this printer can only be watched, it doesn't take commands over the network")
}

func printerAct(ctx context.Context, c *Client, id, action string) error {
	user, err := c.Secret("user")
	if err != nil {
		return err
	}
	if id == "printer" {
		op := map[string]int{Stop: ippPause, Start: ippResume, Identify: ippIdentify}[action]
		if op == 0 {
			return errors.New("unknown action")
		}
		_, err = ipp(ctx, c, op, user)
		return err
	}
	n, bad := strconv.Atoi(strings.TrimPrefix(id, "job/"))
	if !strings.HasPrefix(id, "job/") || bad != nil || n <= 0 || action != Cancel {
		return errors.New("unknown job or action")
	}
	_, err = ipp(ctx, c, ippCancelJob, user, ippAttr{ippInteger, "job-id", []any{n}})
	var no *ippError
	if errors.As(err, &no) && no.status >= 0x0401 && no.status <= 0x0403 {
		return errors.New("the printer didn't allow this. It may cancel only jobs sent under the name you gave when you turned on controls")
	}
	return err
}
