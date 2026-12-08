package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/h4ux/homeowl/internal/analytics"
)

func TestBlockedAttempts(t *testing.T) {
	base := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	at := func(h float64) int64 { return base.Add(time.Duration(h * float64(time.Hour))).UnixMilli() }
	mention := func(mac string, h float64, key, msg string) analytics.MacMention {
		return analytics.MacMention{MAC: mac, TS: at(h), Source: "event", Key: key, Msg: msg}
	}
	devs := []blockedDev{
		{MAC: "00:11:22:00:00:01", Name: "Kid's console", Why: "approval", Since: base.Unix()},
		{MAC: "00:11:22:00:00:02", Name: "Old phone", Why: "unifi"},
		{MAC: "00:11:22:00:00:03", Name: "Quiet", Why: "kept", Since: base.Unix()},
	}
	ms := []analytics.MacMention{
		mention("00:11:22:00:00:01", 50, "EVT_WU_Connected", "User[00:11:22:00:00:01] has connected"),
		mention("00:11:22:00:00:01", 26, "", "hostapd: STA 00:11:22:00:00:01 denied"),
		mention("00:11:22:00:00:01", 0.01, "EVT_WU_Disconnected", "kicked as it was blocked"), // the block itself taking effect
		mention("00:11:22:00:00:01", -1, "EVT_WU_Connected", "before the block"),
		mention("00:11:22:00:00:02", 30, "EVT_WU_Connected", "tried again"),
		mention("00:11:22:00:00:02", 20, "EVT_AD_ClientBlocked", "Admin blocked by owner"), // blocked in UniFi here
		mention("00:11:22:00:00:02", 10, "EVT_WU_Connected", "connected before it was blocked"),
	}
	got := blockedAttempts(devs, ms)
	if len(got) != 3 {
		t.Fatalf("got %d devices", len(got))
	}
	kid, old, quiet := got[0], got[1], got[2]
	if kid["mac"] != "00:11:22:00:00:01" || kid["attempts"] != 2 || kid["days"] != 2 || kid["mistake"] != true || kid["last"] != at(50) {
		t.Fatalf("console: %+v", kid)
	}
	if old["attempts"] != 1 || old["since"] != at(20) || old["mistake"] != false {
		t.Fatalf("blocked in UniFi: %+v", old)
	}
	if quiet["attempts"] != 0 || quiet["last"] != nil {
		t.Fatalf("no tries: %+v", quiet)
	}
}

func TestApprovalAlertInsteadOfBlockAndBlockedLog(t *testing.T) {
	var mu sync.Mutex
	var cmds []string
	now := time.Now().Unix()
	known := fmt.Sprintf(`[{"mac":"00:11:22:00:00:01","name":"Living room TV","last_seen":%d},{"mac":"00:11:22:00:00:07","hostname":"old-phone","blocked":true}]`, now-600)
	console := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/integration/v1/info"):
			_, _ = w.Write([]byte(`{"applicationVersion":"9.0"}`))
		case strings.HasSuffix(r.URL.Path, "/rest/user"):
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"},"data":` + known + `}`))
		case strings.HasSuffix(r.URL.Path, "/stat/sta"):
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"},"data":[]}`))
		case strings.HasSuffix(r.URL.Path, "/stat/event"): // the console's event log: the blocked devices trying again
			ms := time.Now().UnixMilli()
			_, _ = fmt.Fprintf(w, `{"meta":{"rc":"ok"},"data":[
				{"_id":"a","time":%d,"key":"EVT_WU_Connected","msg":"User[00:11:22:00:00:99] has connected","user":"00:11:22:00:00:99"},
				{"_id":"b","time":%d,"key":"EVT_WU_Connected","msg":"User has connected","user":"00:11:22:00:00:07"},
				{"_id":"c","time":%d,"key":"EVT_WU_Connected","msg":"User[00:11:22:00:00:99] has connected","user":"00:11:22:00:00:99"}]}`,
				ms-10*60000, ms-20*60000, ms-2*86400000)
		case strings.HasSuffix(r.URL.Path, "/cmd/stamgr"):
			b, _ := io.ReadAll(r.Body)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			mu.Lock()
			cmds = append(cmds, fmt.Sprint(m["cmd"], " ", m["mac"]))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"},"data":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer console.Close()
	a, err := New(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.An.OpenDB(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.UniFi.Connect(console.URL, "test-key", false, "default"); err != nil {
		t.Fatal(err)
	}
	got := func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), cmds...) }
	if _, err := a.approvalAPI("set", map[string]any{"on": true}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.approvalAPI("when_due", map[string]any{"value": "sometimes"}, "admin"); err == nil {
		t.Fatal("an unknown choice was accepted")
	}
	if _, err := a.approvalAPI("when_due", map[string]any{"value": "alert"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if a.Cfg.Get().Onboard.WhenDue != "alert" {
		t.Fatal("not saved")
	}

	// a new device: left online, one alert, listed until someone decides
	console2 := map[string]any{"mac": "00:11:22:00:00:99", "hostname": "game-console", "essid": "Example Home"}
	a.approvalTick([]map[string]any{console2})
	a.approvalTick([]map[string]any{console2})
	if c := got(); len(c) != 0 {
		t.Fatalf("alert instead of block, but UniFi got %v", c)
	}
	n := 0
	for _, al := range a.Alerts.List() {
		if al.Kind == "approval" && al.Data["mac"] == "00:11:22:00:00:99" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d alerts, want one", n)
	}
	w, _ := a.approvalView()["watch"].([]map[string]any)
	if len(w) != 1 || w[0]["mac"] != "00:11:22:00:00:99" {
		t.Fatalf("watch list: %+v", w)
	}
	// blocking it from the list goes through UniFi; then it's in the blocked log
	if _, err := a.approvalAPI("block", map[string]any{"mac": "00:11:22:00:00:99"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if c := got(); len(c) != 1 || c[0] != "block-sta 00:11:22:00:00:99" {
		t.Fatalf("UniFi commands = %v", c)
	}
	if w, _ := a.approvalView()["watch"].([]map[string]any); len(w) != 0 {
		t.Fatalf("still watched after the block: %+v", w)
	}

	// it was blocked an hour ago and keeps trying (10 minutes ago, and two days ago from before the block, which
	// doesn't count), and so does a device blocked in UniFi
	st := a.approval.load()
	d := st.Blocked["00:11:22:00:00:99"]
	d.At -= 3600
	st.Blocked["00:11:22:00:00:99"] = d
	_ = a.approval.save(st)
	a.An.SyncUniFi()
	v := a.blockedLogView(7)
	devs, _ := v["devices"].([]map[string]any)
	if v["blocked"] != 2 || len(devs) != 2 || devs[0]["mac"] != "00:11:22:00:00:99" || devs[0]["attempts"] != 1 || devs[0]["why"] != "approval" ||
		devs[1]["why"] != "unifi" || devs[1]["attempts"] != 1 {
		t.Fatalf("log: %+v", v)
	}
	if v := a.blockedLogView(99); v["days"] != 7 {
		t.Fatalf("days = %v", v["days"])
	}
}
