package server

import (
	"sort"
	"strings"
	"time"

	"github.com/h4ux/homeowl/internal/analytics"
	"github.com/h4ux/homeowl/internal/unifi"
)

// Blocked devices that tried to connect (Devices › All devices › Blocked): a device blocked by mistake (a family
// phone with a new private address, a console approval never reached) keeps trying, and every try shows up in
// UniFi's event log or, when the access points send their syslog to HomeOwl, in that. HomeOwl looks for the blocked
// devices' addresses there, after the moment each was blocked, so the ones that keep knocking stand out.

// blockedDev: a device that's blocked, by device approval (waiting or kept blocked) or in UniFi.
type blockedDev struct {
	MAC, Name, Why string // Why: approval, kept or unifi
	Since          int64  // when it was blocked (unix seconds; 0 = HomeOwl doesn't know)
}

// blockedDevices: device approval's blocks, and the clients UniFi lists as blocked.
func (a *App) blockedDevices() []blockedDev {
	s := a.approval
	s.mu.Lock()
	st := s.load()
	s.mu.Unlock()
	out := []blockedDev{}
	have := map[string]bool{}
	for mac, d := range st.Blocked {
		why := "approval"
		if d.Kept {
			why = "kept"
		}
		out = append(out, blockedDev{MAC: mac, Name: orStr(d.Name, orStr(d.Hostname, d.Vendor)), Why: why, Since: d.At})
		have[mac] = true
	}
	if a.UniFi.Connected() {
		if st, d := a.UniFi.Get(a.UniFi.SitePath("rest/user", false)); st == 200 {
			for _, u := range unifi.List(d) {
				mac := strings.ToLower(str(u, "mac"))
				if u["blocked"] != true || mac == "" || have[mac] {
					continue
				}
				have[mac] = true
				out = append(out, blockedDev{MAC: mac, Name: orStr(str(u, "name"), orStr(str(u, "hostname"), str(u, "oui"))), Why: "unifi"})
			}
		}
	}
	return out
}

// adminRow: a log line about someone blocking or unblocking the device (not the device trying to join).
func adminRow(m analytics.MacMention) (admin, block bool) {
	msg := strings.ToLower(m.Msg)
	admin = strings.HasPrefix(m.Key, "EVT_AD_") || strings.Contains(msg, "blocked by") || strings.Contains(msg, "unblocked")
	return admin, admin && strings.Contains(strings.ToLower(m.Key+" "+msg), "block") && !strings.Contains(strings.ToLower(m.Key+" "+msg), "unblock")
}

// blockedAttempts: for each blocked device, the log lines naming it after it was blocked (the last admin block in
// the logs, or device approval's), newest first.
func blockedAttempts(devs []blockedDev, ms []analytics.MacMention) []map[string]any {
	by := map[string][]analytics.MacMention{}
	for _, m := range ms {
		by[m.MAC] = append(by[m.MAC], m)
	}
	out := []map[string]any{}
	for _, d := range devs {
		rows := by[d.MAC]
		at := d.Since * 1000
		for _, r := range rows {
			if _, blk := adminRow(r); blk && r.TS > at {
				at = r.TS
			}
		}
		var tries []analytics.MacMention
		days := map[string]bool{}
		for _, r := range rows {
			if admin, _ := adminRow(r); admin || (at > 0 && r.TS <= at+60_000) { // the block itself, and the moment it took
				continue
			}
			tries = append(tries, r)
			days[time.UnixMilli(r.TS).Format("2006-01-02")] = true
		}
		x := map[string]any{"mac": d.MAC, "name": d.Name, "why": d.Why, "since": at, "attempts": len(tries), "days": len(days),
			"mistake": len(tries) >= 10 || len(days) >= 2}
		if len(tries) > 0 {
			x["last"], x["first"] = tries[0].TS, tries[len(tries)-1].TS
			x["recent"] = tries[:min(len(tries), 10)]
		}
		out = append(out, x)
	}
	sort.SliceStable(out, func(i, j int) bool {
		li, _ := out[i]["last"].(int64)
		lj, _ := out[j]["last"].(int64)
		return li > lj
	})
	return out
}

// blockedLogView: the blocked devices and their tries in the last days (1–30, default 7).
func (a *App) blockedLogView(days int) map[string]any {
	if days < 1 || days > 30 {
		days = 7
	}
	devs := a.blockedDevices()
	res := map[string]any{"days": days, "blocked": len(devs), "analytics": a.An.Open(), "syslog": a.Cfg.Get().Analytics.SyslogEnabled}
	if !a.An.Open() {
		res["devices"] = blockedAttempts(devs, nil)
		return res
	}
	macs := make([]string, len(devs))
	for i, d := range devs {
		macs[i] = d.MAC
	}
	ms, err := a.An.MacMentions(macs, time.Now().AddDate(0, 0, -days), 20000)
	if err != nil {
		res["error"] = err.Error()
	}
	res["devices"] = blockedAttempts(devs, ms)
	return res
}
