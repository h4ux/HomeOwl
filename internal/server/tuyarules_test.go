package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/h4ux/homeowl/internal/config"
	"github.com/h4ux/homeowl/internal/tuya"
)

func ruleDev(id, name string, online bool, st ...tuya.Status) tuyaDev {
	return tuyaDev{Device: tuya.Device{ID: id, Name: name, Category: "cz", Online: online, Status: st}}
}

func TestTuyaRuleCheck(t *testing.T) {
	r := newTuyaRules(t.TempDir())
	r.Rules = []tuyaRule{
		{ID: "on", Device: "*", When: "on_for", Minutes: 60, Repeat: 30},
		{ID: "hot", Device: "d2", When: "above", Reading: "temperature", Value: 30, Minutes: 10},
		{ID: "gone", Device: "d2", When: "offline_for", Minutes: 120},
		{ID: "flip", Device: "d1", Switch: "switch_2", When: "turned_on"},
		{ID: "night", Device: "d1", Switch: "switch_1", When: "on_for", Minutes: 5, From: 22, To: 6},
	}
	t0 := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	plug := func(on1, on2 bool) tuyaDev {
		return ruleDev("d1", "Boiler", true, tuya.Status{Code: "switch_1", Value: on1}, tuya.Status{Code: "switch_2", Value: on2})
	}
	sensor := func(online bool, temp float64) tuyaDev {
		return ruleDev("d2", "Freezer sensor", online, tuya.Status{Code: "va_temperature", Value: temp})
	}
	titles := func(fs []tuyaFire) []string {
		var l []string
		for _, f := range fs {
			l = append(l, f.Title)
		}
		return l
	}

	if f := r.check([]tuyaDev{plug(true, false), sensor(true, 305)}, at(0)); len(f) != 0 {
		t.Fatalf("nothing has lasted yet: %v", titles(f))
	}
	if f := r.check([]tuyaDev{plug(true, true), sensor(true, 310)}, at(12)); len(f) != 2 {
		t.Fatalf("want the switch turned on and the temperature: %v", titles(f))
	} else if f[1].Title != "Boiler: Switch 2 turned on" || f[1].Level != "info" ||
		f[0].Title != "Freezer sensor: temperature over 30°C" || !strings.HasPrefix(f[0].Body, "It's 31°C now, for 12 minutes") {
		t.Fatalf("fires = %+v", f)
	}
	if f := r.check([]tuyaDev{plug(true, true), sensor(true, 310)}, at(20)); len(f) != 0 {
		t.Fatalf("each alert once: %v", titles(f))
	}
	f := r.check([]tuyaDev{plug(true, true), sensor(true, 250)}, at(61))
	if len(f) != 1 || f[0].Title != "Boiler: Switch 1 has been on for 61 minutes" {
		t.Fatalf("on for an hour: %v", titles(f))
	}
	if f := r.check([]tuyaDev{plug(true, true), sensor(true, 250)}, at(80)); len(f) != 1 || !strings.Contains(f[0].Title, "Switch 2") {
		t.Fatalf("switch 2 (on since minute 12) after an hour: %v", titles(f))
	}
	if f := r.check([]tuyaDev{plug(true, false), sensor(true, 250)}, at(92)); len(f) != 1 || !strings.Contains(f[0].Title, "Switch 1 has been on for 1.5 hours") {
		t.Fatalf("a reminder after 30 more minutes: %v", titles(f))
	}
	// switch 2 went off: it starts afresh
	if f := r.check([]tuyaDev{plug(true, true), sensor(true, 250)}, at(100)); len(f) != 1 || f[0].Title != "Boiler: Switch 2 turned on" {
		t.Fatalf("switch 2 again: %v", titles(f))
	}
	// offline: its readings and switches keep what was seen; the device rule counts
	if f := r.check([]tuyaDev{plug(true, true), sensor(false, 0)}, at(101)); len(f) != 0 {
		t.Fatalf("just went offline: %v", titles(f))
	}
	if f := r.check([]tuyaDev{plug(false, false), sensor(false, 0)}, at(222)); len(f) != 1 || f[0].Title != "Freezer sensor has been offline for 2 hours" {
		t.Fatalf("offline for two hours (the plug's switches unknown): %v", titles(f))
	}

	// only between 22:00 and 06:00
	n := newTuyaRules(t.TempDir())
	n.Rules = []tuyaRule{{ID: "night", Device: "d1", Switch: "switch_1", When: "on_for", Minutes: 5, From: 22, To: 6, TurnOff: true}}
	ev := time.Date(2026, 3, 2, 21, 50, 0, 0, time.UTC)
	for _, m := range []int{0, 9} { // on since 21:50, but the clock starts with the first reading in the hours
		if f := n.check([]tuyaDev{plug(true, false)}, ev.Add(time.Duration(m)*time.Minute)); len(f) != 0 {
			t.Fatalf("before the hours: %v", titles(f))
		}
	}
	if f := n.check([]tuyaDev{plug(true, false)}, ev.Add(12*time.Minute)); len(f) != 0 {
		t.Fatalf("the first reading in the hours: %v", titles(f))
	}
	f = n.check([]tuyaDev{plug(true, false)}, ev.Add(18*time.Minute))
	if len(f) != 1 || len(f[0].TurnOff) != 1 || f[0].TurnOff[0] != "switch_1" {
		t.Fatalf("in the hours, turn it off: %+v", f)
	}

	// kept across restarts; a removed rule's state goes
	if r2 := newTuyaRules(filepath.Dir(r.path)); len(r2.Rules) != 5 || len(r2.State) == 0 {
		t.Fatalf("reloaded %d rules, %d states", len(r2.Rules), len(r2.State))
	}
	r.Rules = r.Rules[:1]
	r.check([]tuyaDev{plug(true, true), sensor(true, 250)}, at(300))
	for k := range r.State {
		if !strings.HasPrefix(k, "on|") {
			t.Fatalf("state of a removed rule kept: %s", k)
		}
	}
}

func TestInHours(t *testing.T) {
	for _, c := range []struct {
		from, to, h int
		in          bool
	}{{0, 0, 3, true}, {8, 18, 8, true}, {8, 18, 18, false}, {22, 6, 23, true}, {22, 6, 3, true}, {22, 6, 6, false}, {22, 6, 12, false}} {
		if got := inHours(c.from, c.to, c.h); got != c.in {
			t.Errorf("inHours(%d, %d, %d) = %v", c.from, c.to, c.h, got)
		}
	}
}

func TestTuyaRulesAlertAndTurnOff(t *testing.T) {
	a := checkinApp(t)
	var mu sync.Mutex
	var cmds []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/v1.0/token":
			_, _ = w.Write([]byte(`{"success":true,"result":{"access_token":"tok","expire_time":7200}}`))
		case strings.HasSuffix(r.URL.Path, "/associated-users/devices"):
			_, _ = w.Write([]byte(`{"success":true,"result":{"has_more":false,"devices":[{"id":"bf00000000000002","name":"Heater plug","category":"cz","online":true,
				"status":[{"code":"switch_1","value":true},{"code":"cur_power","value":21000}]}]}}`))
		case strings.HasSuffix(r.URL.Path, "/commands"):
			mu.Lock()
			cmds = append(cmds, string(b))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"success":true,"result":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	tuya.Regions["test"] = srv.URL
	defer delete(tuya.Regions, "test")
	ctx := context.Background()
	if _, err := a.tuyaAPI(ctx, "settings", map[string]any{"mode": "cloud", "region": "test", "access_id": "cid", "access_secret": "sec"}, "admin"); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []map[string]any{
		{"device": "bf00000000000002", "when": "sometimes"},
		{"device": "bf00000000000002", "when": "on_for"},                                // no time
		{"device": "bf00000000000002", "when": "on_for", "minutes": float64(1.5)},       // not whole
		{"device": "bf00000000000002", "when": "above", "value": float64(1)},            // no reading
		{"device": "bf00000000000002", "when": "on_for", "minutes": "x"},                // not a number
		{"device": "bf00000000000002", "when": "on_for", "minutes": 5.0, "from": 24.0},  // no such hour
		{"device": "bf00000000000002", "when": "on_for", "minutes": 5.0, "switch": "x"}, // no such switch
		{"device": "nope", "when": "on_for", "minutes": 5.0},
	} {
		if _, err := a.tuyaAPI(ctx, "rule", bad, "admin"); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	v, err := a.tuyaAPI(ctx, "rule", map[string]any{"device": "bf00000000000002", "when": "on_for", "minutes": "30", "turn_off": true}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.tuyaAPI(ctx, "rule", map[string]any{"device": "bf00000000000002", "when": "above", "reading": "power", "value": 2000.0, "turn_off": true}, "admin"); err != nil {
		t.Fatal(err)
	}
	rules := v["rules"].(map[string]any)["rules"].([]map[string]any)
	if len(rules) != 1 || rules[0]["minutes"] != 30 || rules[0]["turn_off"] != true {
		t.Fatalf("rules: %+v", rules)
	}
	if a.tuyaView(false)["rules"] != nil {
		t.Fatal("viewers don't see the rules")
	}

	// alerts off: the power rule still turns it off, quietly
	if _, err := a.tuyaAPI(ctx, "rule-alerts", map[string]any{"on": false}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := a.tuyaSync(); err != nil {
		t.Fatal(err)
	}
	if len(a.Alerts.List()) != 0 || len(cmds) != 1 || !strings.Contains(cmds[0], `"value":false`) {
		t.Fatalf("alerts %d, commands %v", len(a.Alerts.List()), cmds)
	}
	_ = a.Cfg.Update(func(c *config.Config) { c.Alerts.Tuya = "" })
	if err := a.tuyaSync(); err != nil { // the cloud says it's on again; the power rule has said its piece
		t.Fatal(err)
	}

	// on for 30 minutes (the cloud still says on): alert and turn it off, logged as the rule's doing
	a.tuyaRulesCheck(time.Now().Add(31 * time.Minute))
	l := a.Alerts.List()
	if len(l) != 1 || len(cmds) != 2 || l[0].Kind != "tuya_rule" || l[0].Title != "Heater plug has been on for 31 minutes" || !strings.Contains(l[0].Body, "HomeOwl turned it off.") {
		t.Fatalf("alerts: %+v", l)
	}
	ruled := 0
	for _, c := range a.Changes.List() {
		if c.By == "HomeOwl (alert rule)" && c.OK {
			ruled++
		}
	}
	if ruled != 2 {
		t.Fatalf("turned off by the rules %d times in History › Changes", ruled)
	}

	if _, err := a.tuyaAPI(ctx, "rule-remove", map[string]any{"id": rules[0]["id"]}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.tuyaAPI(ctx, "rule-remove", map[string]any{"id": rules[0]["id"]}, "admin"); err == nil {
		t.Fatal("removed twice")
	}
	if n := len(a.tuyaRules.list()); n != 1 {
		t.Fatalf("%d rules left", n)
	}
}
