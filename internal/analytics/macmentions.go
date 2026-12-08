package analytics

import (
	"errors"
	"strings"
	"time"
)

// MacMention is one UniFi event or syslog line that names a device's address (for the blocked-devices log:
// a blocked device trying to join shows up in the access points' and the console's logs).
type MacMention struct {
	MAC    string `json:"mac"`
	TS     int64  `json:"ts"`     // unix ms
	Source string `json:"source"` // event, system-log or syslog
	Key    string `json:"key"`    // UniFi's event key (EVT_WU_…), or the syslog line's kind
	Msg    string `json:"msg"`
}

// MacMentions: the events and syslog lines since a time that name any of these addresses (lower case, with
// colons), newest first, at most limit.
func (e *Engine) MacMentions(macs []string, since time.Time, limit int) ([]MacMention, error) {
	if e.db == nil {
		return nil, errors.New("analytics isn't running")
	}
	if len(macs) == 0 {
		return []MacMention{}, nil
	}
	if len(macs) > 500 {
		macs = macs[:500]
	}
	vals, args, seen := []string{}, []any{}, map[string]bool{}
	for _, m := range macs {
		if m = strings.ToLower(m); !seen[m] {
			seen[m] = true
			vals = append(vals, "(?)")
			args = append(args, m)
		}
	}
	args = append(args, since.UTC(), since.UTC(), limit)
	q := `WITH m(mac) AS (VALUES ` + strings.Join(vals, ",") + `)
		SELECT mac, ts, src, k, msg FROM (
			SELECT m.mac AS mac, e.ts, e.source AS src, coalesce(e.key, '') AS k, coalesce(e.msg, '') AS msg
			FROM events e JOIN m ON contains(lower(coalesce(e.raw, '')), m.mac) OR contains(lower(coalesce(e.msg, '')), m.mac)
			WHERE e.ts >= ?
			UNION ALL
			SELECT m.mac, s.ts, 'syslog', coalesce(s.kind, ''), coalesce(s.msg, '')
			FROM syslog s JOIN m ON contains(lower(coalesce(s.msg, '')), m.mac)
			WHERE s.ts >= ?) x
		ORDER BY ts DESC LIMIT ?`
	rows, err := e.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MacMention{}
	for rows.Next() {
		var x MacMention
		var ts time.Time
		if err := rows.Scan(&x.MAC, &ts, &x.Source, &x.Key, &x.Msg); err != nil {
			return nil, err
		}
		x.TS = ts.UnixMilli()
		out = append(out, x)
	}
	return out, rows.Err()
}
