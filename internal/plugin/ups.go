package plugin

import (
	"fmt"
	"slices"
	"strings"
)

// The states of a UPS. An automatic shutdown acts on UPSBattery and UPSLow, so
// anything that isn't clear is UPSUnknown.
const (
	UPSOnline  = "online"
	UPSBattery = "battery"
	UPSLow     = "low" // on battery and nearly empty
	UPSOff     = "off"
	UPSUnknown = "unknown"
)

// UPS is a battery backup that a system reads.
type UPS struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	State   string  `json:"state"`
	Charge  float64 `json:"charge"`  // percent, -1 unknown
	Runtime int64   `json:"runtime"` // seconds left, 0 unknown
	Load    float64 `json:"load"`    // percent, -1 unknown
	Detail  string  `json:"detail,omitempty"`
}

// upsNearlyEmpty is the charge in percent at which a UPS on battery counts as low.
const upsNearlyEmpty = 10

// upsState reads the status words of apcupsd (ONLINE, ONBATT, LOWBATT) and of
// NUT (OL, OB, LB).
func upsState(words []string, charge float64) string {
	has := func(names ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return slices.Contains(names, strings.ToUpper(w)) })
	}
	mains, battery := has("ONLINE", "OL"), has("ONBATT", "OB")
	switch {
	// A self-test or calibration runs on battery too, and lost contact says nothing about now.
	case has("COMMLOST", "NOCOMM", "CAL", "SELFTEST", "TEST"), mains == battery && !has("OFF"):
		return UPSUnknown
	case battery && (has("LOWBATT", "LB") || charge >= 0 && charge <= upsNearlyEmpty):
		return UPSLow
	case battery:
		return UPSBattery
	case has("OFF"):
		return UPSOff
	}
	return UPSOnline
}

// addUPS lists a UPS and reports what is wrong with it.
func (s *Snapshot) addUPS(u UPS, words []string) {
	s.UPS = append(s.UPS, u)
	left := ""
	if u.Charge >= 0 {
		left = fmt.Sprintf(", %.0f%% left", u.Charge)
	}
	switch u.State {
	case UPSBattery:
		s.Report(AboutUPS, "bad", "Running on UPS battery%s", left)
	case UPSLow:
		s.Report(AboutUPS, "bad", "The UPS battery is nearly empty%s", left)
	case UPSOff:
		s.Report(AboutUPS, "warn", "UPS %s is switched off", u.Name)
	case UPSUnknown:
		s.Report(AboutUPS, "warn", "UPS %s doesn't say whether the power is on", u.Name)
	}
	for _, w := range words {
		switch strings.ToUpper(w) {
		case "REPLACEBATT", "RB":
			s.Report(AboutUPS, "warn", "UPS %s needs a new battery", u.Name)
		case "OVERLOAD", "OVER":
			s.Report(AboutUPS, "bad", "UPS %s is overloaded", u.Name)
		}
	}
}
