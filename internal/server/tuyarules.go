package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/h4ux/homeowl/internal/alerts"
	"github.com/h4ux/homeowl/internal/config"
)

// Tuya alert rules: "the boiler has been on for 2 hours", "the freezer is above -10 °C", "the plug draws over
// 2000 W", "the sensor has been offline for a day". Checked after every Tuya read (every 2 minutes on the home
// network, 5 through the cloud), so times are as good as that. A rule can also turn the switch off.

// tuyaRule is one rule, for one device or for every device ("*").
type tuyaRule struct {
	ID      string  `json:"id"`
	Device  string  `json:"device"`            // a device id, or "*" for every device
	Switch  string  `json:"switch,omitempty"`  // on/off rules: the switch's code ("" = any of its switches)
	When    string  `json:"when"`              // see tuyaWhen
	Reading string  `json:"reading,omitempty"` // above/below: power, temperature, humidity, battery…
	Value   float64 `json:"value,omitempty"`   // above/below: the limit
	Minutes int     `json:"minutes,omitempty"` // *_for: how long; above/below: for at least this long (0 = at once)
	Repeat  int     `json:"repeat,omitempty"`  // remind every this many minutes while it lasts (0 = once)
	From    int     `json:"from,omitempty"`    // only between these hours of the day (From == To: any time)
	To      int     `json:"to,omitempty"`
	TurnOff bool    `json:"turn_off,omitempty"` // also turn the switch off (on_for, above)
	Off     bool    `json:"off,omitempty"`      // paused
}

var tuyaWhen = map[string]string{
	"on_for":      "on for longer than",
	"off_for":     "off for longer than",
	"turned_on":   "turned on",
	"turned_off":  "turned off",
	"above":       "above",
	"below":       "below",
	"offline_for": "offline for longer than",
}

// tuyaRuleState: what a rule saw last for one device and switch (or reading).
type tuyaRuleState struct {
	Since int64  `json:"since,omitempty"` // when the condition started to hold (unix ms)
	Fired int64  `json:"fired,omitempty"` // when it last alerted in this episode
	Last  string `json:"last,omitempty"`  // on/off the last time (for turned_on / turned_off)
}

type tuyaRuleStore struct {
	mu    sync.Mutex
	path  string
	Rules []tuyaRule                `json:"rules"`
	State map[string]*tuyaRuleState `json:"state,omitempty"`
}

func newTuyaRules(dir string) *tuyaRuleStore {
	r := &tuyaRuleStore{path: filepath.Join(dir, "tuya-rules.json")}
	if b, err := os.ReadFile(r.path); err == nil {
		_ = json.Unmarshal(b, r)
	}
	if r.State == nil {
		r.State = map[string]*tuyaRuleState{}
	}
	return r
}

func (r *tuyaRuleStore) saveLocked() {
	b, _ := json.MarshalIndent(r, "", " ")
	if err := config.WriteFileAtomic(r.path, b, 0o600); err != nil {
		log.Printf("tuya rules: %v", err)
	}
}

func (r *tuyaRuleStore) list() []tuyaRule {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]tuyaRule{}, r.Rules...)
}

// tuyaFire is a rule that went off: what to tell, and the switch to turn off ("" = none).
type tuyaFire struct {
	Rule    tuyaRule
	Dev     string
	Title   string
	Body    string
	TurnOff []string
	Level   string
}

func inHours(from, to, h int) bool {
	switch {
	case from == to:
		return true
	case from < to:
		return h >= from && h < to
	}
	return h >= from || h < to // over midnight, 22–6
}

// check runs every rule against the devices as they were just read, and returns those that go off.
func (r *tuyaRuleStore) check(devs []tuyaDev, now time.Time) []tuyaFire {
	r.mu.Lock()
	defer r.mu.Unlock()
	ms := now.UnixMilli()
	seen := map[string]bool{}
	var out []tuyaFire
	for _, ru := range r.Rules {
		if ru.Off {
			continue
		}
		in := inHours(ru.From, ru.To, now.Hour())
		for _, d := range devs {
			if ru.Device != "*" && ru.Device != d.ID {
				continue
			}
			// each thing the rule watches on this device: a switch, a reading, or the device itself
			type item struct {
				sub, label string
				hold       bool // the condition holds now
				on         *bool
				val        float64
				unit       string
			}
			var items []item
			switch ru.When {
			case "offline_for":
				items = append(items, item{hold: !d.Online})
			case "on_for", "off_for", "turned_on", "turned_off":
				if !d.Online {
					continue // its switches aren't known: keep what was seen
				}
				sws := tuyaSwitchList(d)
				for _, sw := range sws {
					code := sw["code"].(string)
					if ru.Switch != "" && ru.Switch != code {
						continue
					}
					on := sw["on"] == true
					label := ""
					if len(sws) > 1 {
						label = sw["label"].(string)
					}
					items = append(items, item{sub: code, label: label, on: &on, hold: on == (ru.When == "on_for" || ru.When == "turned_on")})
				}
			case "above", "below":
				if !d.Online {
					continue
				}
				for _, rd := range tuyaReadingVals(d) {
					if rd.Key == ru.Reading {
						h := rd.Val > ru.Value
						if ru.When == "below" {
							h = rd.Val < ru.Value
						}
						items = append(items, item{sub: rd.Key, label: rd.Label, hold: h, val: rd.Val, unit: rd.Unit})
						break
					}
				}
			}
			for _, it := range items {
				key := ru.ID + "|" + d.ID + "|" + it.sub
				seen[key] = true
				st := r.State[key]
				if st == nil {
					st = &tuyaRuleState{}
					r.State[key] = st
				}
				name := d.Name
				if it.label != "" {
					name += ": " + it.label
				}
				fire := func(title, body string) {
					f := tuyaFire{Rule: ru, Dev: d.ID, Title: title, Body: body, Level: "warn"}
					if ru.TurnOff && (ru.When == "on_for" || ru.When == "above") {
						if it.sub != "" && ru.When == "on_for" {
							f.TurnOff = []string{it.sub}
						} else {
							for _, sw := range tuyaSwitches(d) {
								if sw["on"] == true {
									f.TurnOff = append(f.TurnOff, sw["code"].(string))
								}
							}
						}
					}
					if ru.When == "turned_on" || ru.When == "turned_off" {
						f.Level = "info"
					}
					out = append(out, f)
					st.Fired = ms
				}
				switch ru.When {
				case "turned_on", "turned_off":
					cur := map[bool]string{true: "on", false: "off"}[*it.on]
					if st.Last != "" && st.Last != cur && it.hold && in {
						fire(fmt.Sprintf("%s turned %s", name, cur), tuyaWhere(d))
					}
					st.Last = cur
					continue
				}
				if !it.hold || !in {
					st.Since, st.Fired = 0, 0 // over (or outside the hours): the next time starts afresh
					continue
				}
				if st.Since == 0 {
					st.Since = ms
				}
				lasted := time.Duration(ms-st.Since) * time.Millisecond
				if lasted < time.Duration(ru.Minutes)*time.Minute {
					continue
				}
				if st.Fired != 0 && (ru.Repeat <= 0 || time.Duration(ms-st.Fired)*time.Millisecond < time.Duration(ru.Repeat)*time.Minute) {
					continue
				}
				long := durWords(math.Max(lasted.Minutes(), float64(ru.Minutes)))
				switch ru.When {
				case "on_for":
					fire(fmt.Sprintf("%s has been on for %s", name, long), tuyaWhere(d))
				case "off_for":
					fire(fmt.Sprintf("%s has been off for %s", name, long), tuyaWhere(d))
				case "offline_for":
					fire(fmt.Sprintf("%s has been offline for %s", name, long), joinNonEmpty(" · ", tuyaWhere(d), d.Err))
				case "above", "below":
					word := map[string]string{"above": "over", "below": "under"}[ru.When]
					title := fmt.Sprintf("%s: %s %s %s", d.Name, strings.ToLower(it.label), word, trimNum(ru.Value)+unitSep(it.unit))
					body := fmt.Sprintf("It's %s%s now", trimNum(it.val), unitSep(it.unit))
					if ru.Minutes > 0 {
						body += fmt.Sprintf(", for %s", long)
					}
					fire(title, joinNonEmpty(" · ", body+".", tuyaWhere(d)))
				}
			}
		}
	}
	for k := range r.State { // rules and devices that are gone
		if !seen[k] {
			id, rest, _ := strings.Cut(k, "|")
			dev, _, _ := strings.Cut(rest, "|")
			if r.ruleIdx(id) < 0 || !hasDev(devs, dev) {
				delete(r.State, k)
			}
		}
	}
	r.saveLocked()
	return out
}

// durWords: "12 minutes", "1.5 hours", "3 days".
func durWords(m float64) string {
	switch {
	case m < 1.5:
		return "a minute"
	case m < 90:
		return fmt.Sprintf("%.0f minutes", m)
	case m < 48*60:
		return trimNum(math.Round(m/6)/10) + " hours"
	}
	return trimNum(math.Round(m/144)/10) + " days"
}

func hasDev(devs []tuyaDev, id string) bool {
	for _, d := range devs {
		if d.ID == id {
			return true
		}
	}
	return false
}

func unitSep(u string) string {
	switch u {
	case "", "%", "°C", "°F":
		return u
	}
	return " " + u
}

func joinNonEmpty(sep string, parts ...string) string {
	var l []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			l = append(l, p)
		}
	}
	return strings.Join(l, sep)
}

// tuyaWhere: "Kitchen" or the device's type, for an alert's second line.
func tuyaWhere(d tuyaDev) string {
	_, room := d.where()
	return orStr(room, d.kind())
}

func (r *tuyaRuleStore) ruleIdx(id string) int {
	for i, x := range r.Rules {
		if x.ID == id {
			return i
		}
	}
	return -1
}

// tuyaRulesCheck: after each read, send what went off (and turn switches off where a rule says so).
func (a *App) tuyaRulesCheck(now time.Time) {
	s := a.tuya
	s.mu.Lock()
	devs := append([]tuyaDev{}, s.Devices...)
	s.mu.Unlock()
	quiet := a.Cfg.Get().Alerts.Tuya == "off" // no alerts, but a rule still turns switches off
	for _, f := range a.tuyaRules.check(devs, now) {
		body := f.Body
		if len(f.TurnOff) > 0 {
			var failed error
			for _, code := range f.TurnOff {
				if err := a.tuyaSwitch(f.Dev, code, false, "HomeOwl (alert rule)"); err != nil {
					failed = err
				}
			}
			if failed != nil {
				body = joinNonEmpty(" · ", body, "HomeOwl couldn't turn it off: "+failed.Error())
			} else {
				body = joinNonEmpty(" · ", body, "HomeOwl turned it off.")
			}
		}
		if quiet {
			continue
		}
		a.Alerts.Add(alerts.Alert{Kind: "tuya_rule", Level: f.Level, Title: f.Title, Body: body,
			Data: map[string]any{"device": f.Dev, "rule": f.Rule.ID}})
	}
}

// tuyaRuleSave adds or changes a rule (no id: a new one) after checking it makes sense.
func (a *App) tuyaRuleSave(body map[string]any) error {
	ru := tuyaRule{ID: s(body, "id"), Device: strings.TrimSpace(s(body, "device")), Switch: s(body, "switch"), When: s(body, "when"),
		Reading: s(body, "reading"), TurnOff: b(body, "turn_off"), Off: b(body, "off")}
	if _, ok := tuyaWhen[ru.When]; !ok {
		return errors.New("pick when the alert goes off")
	}
	num := func(k string) (float64, error) {
		switch v := body[k].(type) {
		case nil:
			return 0, nil
		case float64:
			return v, nil
		case string:
			if strings.TrimSpace(v) == "" {
				return 0, nil
			}
			var f float64
			if _, err := fmt.Sscan(v, &f); err != nil {
				return 0, fmt.Errorf("%s isn't a number", v)
			}
			return f, nil
		}
		return 0, errors.New(k + " isn't a number")
	}
	var err error
	if ru.Value, err = num("value"); err != nil {
		return err
	}
	ints := map[string]*int{"minutes": &ru.Minutes, "repeat": &ru.Repeat, "from": &ru.From, "to": &ru.To}
	for k, p := range ints {
		f, err := num(k)
		if err != nil {
			return err
		}
		if f < 0 || f != math.Trunc(f) {
			return errors.New(k + " must be a whole number, 0 or more")
		}
		*p = int(f)
	}
	if ru.From > 23 || ru.To > 23 {
		return errors.New("hours are 0 to 23")
	}
	if ru.Minutes > 60*24*60 || ru.Repeat > 60*24*60 {
		return errors.New("that's more than 60 days")
	}
	switch ru.When {
	case "on_for", "off_for", "offline_for":
		if ru.Minutes < 1 {
			return errors.New("say for how long")
		}
	case "above", "below":
		if ru.Reading == "" {
			return errors.New("pick the reading")
		}
		ru.Switch = ""
	case "turned_on", "turned_off":
		ru.Minutes, ru.Repeat = 0, 0
	}
	if ru.When == "offline_for" {
		ru.Switch = ""
	}
	if ru.When != "on_for" && ru.When != "above" {
		ru.TurnOff = false
	}
	if ru.Device != "*" {
		st := a.tuya
		st.mu.Lock()
		j := st.find(ru.Device)
		var d tuyaDev
		if j >= 0 {
			d = st.Devices[j]
		}
		st.mu.Unlock()
		if j < 0 {
			return errors.New("that Tuya device is gone")
		}
		if ru.Switch != "" {
			ok := false
			for _, sw := range tuyaSwitches(d) {
				ok = ok || sw["code"] == ru.Switch
			}
			if !ok {
				return errors.New("that device has no such switch")
			}
		}
	} else {
		ru.Switch = "" // every device: any switch
	}
	r := a.tuyaRules
	r.mu.Lock()
	defer r.mu.Unlock()
	if ru.ID == "" {
		if len(r.Rules) >= 200 {
			return errors.New("that's a lot of rules: remove some first")
		}
		buf := make([]byte, 6)
		_, _ = rand.Read(buf)
		ru.ID = hex.EncodeToString(buf)
		r.Rules = append(r.Rules, ru)
	} else {
		i := r.ruleIdx(ru.ID)
		if i < 0 {
			return errors.New("that rule is gone")
		}
		r.Rules[i] = ru
		for k := range r.State { // changed: start afresh
			if strings.HasPrefix(k, ru.ID+"|") {
				delete(r.State, k)
			}
		}
	}
	r.saveLocked()
	return nil
}

func (a *App) tuyaRuleDelete(id string) error {
	r := a.tuyaRules
	r.mu.Lock()
	defer r.mu.Unlock()
	i := r.ruleIdx(id)
	if i < 0 {
		return errors.New("that rule is gone")
	}
	r.Rules = append(r.Rules[:i], r.Rules[i+1:]...)
	r.saveLocked()
	return nil
}

// tuyaRulesView: the rules with what each is doing now (on for how long, alerted when), for the admin's page.
func (a *App) tuyaRulesView() map[string]any {
	r := a.tuyaRules
	r.mu.Lock()
	defer r.mu.Unlock()
	rules := append([]tuyaRule{}, r.Rules...)
	sort.SliceStable(rules, func(i, j int) bool { return rules[i].Device == "*" && rules[j].Device != "*" })
	out := []map[string]any{}
	for _, ru := range rules {
		var since, fired int64
		for k, st := range r.State {
			if strings.HasPrefix(k, ru.ID+"|") {
				if st.Since != 0 && (since == 0 || st.Since < since) {
					since = st.Since
				}
				if st.Fired > fired {
					fired = st.Fired
				}
			}
		}
		out = append(out, map[string]any{"id": ru.ID, "device": ru.Device, "switch": ru.Switch, "when": ru.When, "reading": ru.Reading,
			"value": ru.Value, "minutes": ru.Minutes, "repeat": ru.Repeat, "from": ru.From, "to": ru.To, "turn_off": ru.TurnOff, "off": ru.Off,
			"since": since, "fired": fired})
	}
	return map[string]any{"rules": out, "alerts": a.Cfg.Get().Alerts.Tuya != "off"}
}
