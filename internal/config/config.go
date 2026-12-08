// Package config holds HomeOwl's settings, data-directory layout and migration from earlier app names.
package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const (
	AppName = "HomeOwl"
	AppSlug = "homeowl"
)

// Version is set at build time with -ldflags "-X github.com/h4ux/homeowl/internal/config.Version=…".
var Version = "dev"

// Legacy names this app had before; their data folders are moved over on first start.
var Legacy = []struct{ Name, Slug string }{{"Big Mama", "big-mama"}, {"UniFi Audit", "unifi-audit"}}

type NextDNSAccount struct {
	Slot  string `json:"slot"`
	Label string `json:"label"`
}

type Analytics struct {
	Enabled         bool             `json:"enabled"`
	NextDNSProfiles []string         `json:"nextdns_profiles"`
	NextDNSAll      bool             `json:"nextdns_all"`
	NextDNSAccounts []NextDNSAccount `json:"nextdns_accounts"`
	NextDNSRaw      bool             `json:"nextdns_raw"`
	SyslogEnabled   bool             `json:"syslog_enabled"`
	SyslogPort      int              `json:"syslog_port"`
	SyslogSources   []string         `json:"syslog_sources"`
	RawDays         int              `json:"raw_days"`
	BackfillDays    int              `json:"backfill_days"`
	Timezone        string           `json:"timezone"`
}

type LAN struct {
	Enabled   bool   `json:"enabled"`    // listen on the home network (false = this computer only)
	Port      int    `json:"port"`       // one port serves HTTPS and plain HTTP (plain HTTP only from this computer)
	TLS       bool   `json:"tls"`        // self-signed HTTPS for other devices
	ExtraHost string `json:"extra_host"` // extra hostname allowed in the Host header (e.g. a DNS name you gave it)
}

// Names are easy addresses on the home network, answered by HomeOwl itself over mDNS (Bonjour):
// e.g. http://hi.local opens the device check-in page and http://wifi.local the guest Wi-Fi card.
// Onboard: the setup Wi-Fi (an open network with a portal to the check-in page and no internet). Devices on it
// may check in and get their profile; the profile then moves them to the home Wi-Fi and stops them rejoining it.
type Onboard struct {
	SSID string `json:"ssid,omitempty"` // "" = none
	// Approve: a device that joins the home Wi-Fi for the first time is blocked until an admin approves it,
	// unless it's a checked-in device (internal/server/approval.go)
	Approve bool `json:"approve,omitempty"`
	// GraceMinutes: a new device stays online this long before it's blocked, so there's time to approve it (0 = block
	// at once)
	GraceMinutes int `json:"grace_minutes,omitempty"`
	// WhenDue: what happens to a new device nobody decided on when its grace period ends: "" (blocked), "guest"
	// (moved to the guest network, internal/server/guestmove.go) or "alert" (left online, the admins alerted once)
	WhenDue string `json:"when_due,omitempty"`
	// SkipWiFi: Wi-Fi networks where the profile's NextDNS stands down (planes, hotels: their sign-in pages need
	// ordinary DNS). nil = the starting list of in-flight networks (internal/server/dnsskip.go); [] = none.
	SkipWiFi []string `json:"skip_wifi"`
	// NDPrefix goes before the device's name in what its setup reports to NextDNS ("HO" → "HO Alex's iPhone"), so
	// devices set up by HomeOwl stand out there
	NDPrefix string `json:"nd_prefix,omitempty"`
	// Portal: UniFi's guest portal points at HomeOwl (internal/server/portal.go). Devices on the setup Wi-Fi get the
	// check-in page; devices on the guest Wi-Fi get HomeOwl's sign-in page, which works as the portal did before.
	Portal *Portal `json:"portal,omitempty"`
}

type Portal struct {
	Mode    string `json:"mode"`              // how guest Wi-Fi visitors sign in: "none" (a Connect button) or "password"
	IP      string `json:"ip"`                // HomeOwl's address that UniFi sends portal visits to
	Minutes int    `json:"minutes,omitempty"` // how long a guest stays online
}

type Names struct {
	Checkin string `json:"checkin,omitempty"` // a single label like "hi" → hi.local ("" = off)
	Guest   string `json:"guest,omitempty"`   // a single label like "wifi" → wifi.local ("" = off)
	Port80  bool   `json:"port80,omitempty"`  // older versions: port 80 only with names (now see Short)
	// "" = also listen on port 80, so http://<this computer's IP>/hi and /wifi (and the names) work without a port; "off" = don't
	Short string `json:"short,omitempty"`
	// "" = off; e.g. "home.arpa" → hi.home.arpa and wifi.home.arpa, added as rewrites to every NextDNS profile
	// HomeOwl has a key for (and, on request, as UniFi local DNS records), so any device on the network finds them
	Domain string `json:"domain,omitempty"`
}

// Cert: a Let's Encrypt certificate for <Label>.<Cloudflare zone>, proved through the Cloudflare token. It gives
// HomeOwl trusted HTTPS on the home network and signs the device setup profiles.
type Cert struct {
	Label  string `json:"label,omitempty"`  // "" = off
	Public bool   `json:"public,omitempty"` // also publish <name> → HomeOwl's home address in public DNS
	// "" = also answer HTTPS on port 443 once the certificate is there, so the link needs no :8555; "off" = don't
	Port443 string `json:"port443,omitempty"`
}

// Cloudflare: short links on the user's own domain (wifi.example.com) that redirect to HomeOwl at home.
// The API token is a secret (slot "cloudflare-token").
type Cloudflare struct {
	ZoneID string `json:"zone_id,omitempty"` // "" = off
	Zone   string `json:"zone,omitempty"`    // the domain, e.g. example.com
	Wifi   string `json:"wifi,omitempty"`    // subdomain for the guest Wi-Fi card ("" = none)
	Hi     string `json:"hi,omitempty"`      // subdomain for the check-in page ("" = none)
	AnyIP  bool   `json:"any_ip,omitempty"`  // redirect visits from anywhere, not only from this home's public address
	// HomeOwl's address on the home network that the links lead to ("" = found automatically)
	Address string `json:"address,omitempty"`
}

type Tailscale struct {
	Enabled   bool   `json:"enabled"`    // run HomeOwl as its own device on your tailnet
	Hostname  string `json:"hostname"`   // name on the tailnet → https://<hostname>.<tailnet>.ts.net
	AutoLogin bool   `json:"auto_login"` // a tailnet login linked to a user signs in without a password
	// Tags HomeOwl's device asks for when it joins ("tag:homeowl,tag:server"): a tagged device belongs to the tailnet,
	// not to whoever approved it, so its key doesn't expire and the tailnet policy can name it
	Tags string `json:"tags,omitempty"`
}

// TagList: the tags, one by one.
func (t Tailscale) TagList() []string {
	var out []string
	for _, x := range strings.Split(t.Tags, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

type MCPToken struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Hash     string `json:"hash"`
	Created  int64  `json:"created"`
	LastUsed int64  `json:"last_used"`
}

type MCP struct {
	Mode   string     `json:"mode"` // off | read | guarded | god
	Tokens []MCPToken `json:"tokens"`
}

type Updates struct {
	Check bool `json:"check"` // ask GitHub once in a while whether a newer release exists
}

// Access is UniFi Access (doors). Its API token lives in the secrets store.
type Access struct {
	Host   string `json:"host,omitempty"` // https://host:port when Access isn't on the UniFi console at port 12445
	Unlock bool   `json:"unlock"`         // admins may unlock doors remotely (guarded, logged)
}

type Cameras struct {
	Viewers bool `json:"viewers"` // viewers may see camera pictures and detections too (otherwise admins only)
	// Protect on its own console (a UNVR, Cloud Key or another UniFi OS console) when the Network console
	// doesn't run it, e.g. a Cloud Gateway without storage. Empty: Protect is on the Network console.
	ProtectHost string `json:"protect_host,omitempty"`
	ProtectTLS  bool   `json:"protect_verify_tls,omitempty"`
}

// UPS is a NUT (Network UPS Tools) server HomeOwl watches like upsmon. The password lives in the secrets store.
type UPS struct {
	Enabled      bool        `json:"enabled"`
	Host         string      `json:"host"`
	Port         int         `json:"port"`
	User         string      `json:"user"`
	Name         string      `json:"name"`          // the UPS that powers this computer ("" = the first one)
	Poll         int         `json:"poll"`          // seconds between readings
	Secondary    bool        `json:"secondary"`     // register as a upsmon secondary (LOGIN)
	LowBattery   bool        `json:"low_battery"`   // shut down when the UPS says battery low while on battery
	AfterMinutes int         `json:"after_minutes"` // …or after this long on battery
	BelowCharge  int         `json:"below_charge"`  // …or at this charge (%)
	BelowRuntime int         `json:"below_runtime"` // …or with this many minutes left
	Actions      []UPSAction `json:"actions"`
}

// Tuya (Smart Life) devices under Smart. Mode "cloud" uses a Tuya IoT Platform project (its Access ID and Secret
// are in the secrets store); "local" talks to devices on the home network with their local keys (also there).
// Networks are the subnets to look for devices on; Marked are UniFi clients an admin said are Tuya devices.
type Tuya struct {
	Mode     string   `json:"mode,omitempty"` // "" (off), "cloud", "local"
	Region   string   `json:"region,omitempty"`
	Networks []string `json:"networks,omitempty"`
	Marked   []string `json:"marked,omitempty"`
	Hidden   []string `json:"hidden,omitempty"` // Tuya homes (or HomeOwl houses) whose devices aren't shown
}

// UPSAction runs a script from the UPS scripts folder when an event happens.
type UPSAction struct {
	Event  string `json:"event"`
	Script string `json:"script"`
	Delay  int    `json:"delay"` // seconds; only if the event is still true then
}

type Guest struct {
	SSIDs   []string `json:"ssids"`              // Wi-Fi ids shown on the Guest Wi-Fi page besides UniFi's guest networks
	QRTheme string   `json:"qr_theme,omitempty"` // style of the join code: classic, rounded (default), blue, night, fridge
	// a new password on a schedule: "" (off), "weekly" (RotateDay = weekday, 0 = Sunday) or "monthly" (RotateDay = 1–28)
	Rotate      string `json:"rotate,omitempty"`
	RotateDay   int    `json:"rotate_day,omitempty"`
	RotateHour  int    `json:"rotate_hour,omitempty"`
	RotateSince int64  `json:"rotate_since,omitempty"` // ms: the last rotation, or when the schedule was set
	// Alert: tell the admins when a device joins the guest Wi-Fi for the first time (guests never wait for approval).
	// Alerts.NewDevice "all" (older settings) means the same.
	Alert bool `json:"alert,omitempty"`
	// ForgetDays: guest devices not seen for this many days are removed from UniFi's client list (0 = never)
	ForgetDays int `json:"forget_days,omitempty"`
}

// Alerts: what HomeOwl tells you about. Where it sends them (ntfy, webhook) is kept in the secrets store.
type Alerts struct {
	NewDevice string `json:"new_device,omitempty"` // "" = devices joining your own networks, "all" = guest Wi-Fi too, "off"
	MacOS     bool   `json:"macos,omitempty"`      // also show a macOS notification
	Setup     string `json:"setup,omitempty"`      // "" = when a device stops using its NextDNS setup, "off"
	Internet  string `json:"internet,omitempty"`   // "" = when the internet goes down and comes back, "off"
	Tuya      string `json:"tuya,omitempty"`       // "" = Tuya alert rules alert, "off" (rules that turn switches off still do)
}

// Internet is the internet-quality page: HomeOwl's own reading every minute, speed tests on a schedule, and the
// speed the household pays for (to compare the tests with).
type Internet struct {
	Off       bool    `json:"off,omitempty"`        // no readings (and no outages or verdict)
	SpeedTest string  `json:"speed_test,omitempty"` // "" (off), "daily" (at Hour) or "6h"
	Hour      int     `json:"hour,omitempty"`       // daily: hour of the day, 0–23
	PlanDown  float64 `json:"plan_down,omitempty"`  // Mbps
	PlanUp    float64 `json:"plan_up,omitempty"`
}

// Presence is "who's home": the devices that say a person is home, and the history of arrivals and departures.
type Presence struct {
	Devices     map[string]string `json:"devices,omitempty"`      // MAC (lower case) → person id
	NoHistory   bool              `json:"no_history,omitempty"`   // keep only the current state
	Days        int               `json:"days,omitempty"`         // history to keep (default 90)
	AwayMinutes int               `json:"away_minutes,omitempty"` // away after this long without a device (default 10)
}

// Menubar is the macOS menu bar icon.
type Menubar struct {
	Hide bool   `json:"hide,omitempty"` // shown unless turned off
	Icon string `json:"icon,omitempty"` // outline (default), dot, filled, logo, count
}

// AI: which model suggests categories for uncategorized domains (server/aicat.go). Provider: anthropic (the
// default), openrouter or ollama; Model: the provider's model name ("" = its default); URL: the Ollama server. The
// API keys are secrets, not here.
type AI struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	URL      string `json:"url,omitempty"`
	Daily    bool   `json:"daily,omitempty"` // ask about new uncategorized domains once a day
}

type Config struct {
	Host           string     `json:"host"`
	Site           string     `json:"site"`
	VerifyTLS      bool       `json:"verify_tls"`
	AutoConnect    bool       `json:"auto_connect"`
	RefreshMinutes int        `json:"refresh_minutes"`
	LAN            LAN        `json:"lan"`
	Names          Names      `json:"names"`
	Alerts         Alerts     `json:"alerts"`
	Cloudflare     Cloudflare `json:"cloudflare"`
	Cert           Cert       `json:"cert"`
	Tailscale      Tailscale  `json:"tailscale"`
	MCP            MCP        `json:"mcp"`
	Analytics      Analytics  `json:"analytics"`
	Updates        Updates    `json:"updates"`
	Guest          Guest      `json:"guest"`
	Menubar        Menubar    `json:"menubar"`
	Presence       Presence   `json:"presence"`
	Cameras        Cameras    `json:"cameras"`
	Access         Access     `json:"access"`
	UPS            UPS        `json:"ups"`
	Internet       Internet   `json:"internet"`
	Tuya           Tuya       `json:"tuya"`
	Onboard        Onboard    `json:"onboard"`
	AI             AI         `json:"ai"`
	// Tailscale logins that were admins/viewers in older versions — offered when creating users.
	LegacyAdmins  []string `json:"admins,omitempty"`
	LegacyViewers []string `json:"viewers,omitempty"`
}

func Defaults() Config {
	return Config{
		RefreshMinutes: 5,
		LAN:            LAN{Enabled: true, Port: 8555, TLS: true},
		Tailscale:      Tailscale{Hostname: "homeowl", AutoLogin: true},
		MCP:            MCP{Mode: "off"},
		Updates:        Updates{Check: true},
		Analytics: Analytics{NextDNSAll: true, SyslogPort: 5514, RawDays: 90, BackfillDays: 90,
			NextDNSProfiles: []string{}, SyslogSources: []string{}},
	}
}

// Store guards the config and saves it atomically.
type Store struct {
	mu   sync.RWMutex
	cfg  Config
	path string
}

func Open(dir string) (*Store, error) {
	s := &Store{cfg: Defaults(), path: filepath.Join(dir, "config.json")}
	b, err := os.ReadFile(s.path)
	if err == nil {
		if err := json.Unmarshal(b, &s.cfg); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	c := &s.cfg
	if c.RefreshMinutes <= 0 {
		c.RefreshMinutes = 5
	}
	if c.LAN.Port == 0 {
		c.LAN.Port = 8555
	}
	if c.Tailscale.Hostname == "" {
		c.Tailscale.Hostname = "homeowl"
	}
	if c.MCP.Mode == "" {
		c.MCP.Mode = "off"
	}
	if c.Analytics.SyslogPort == 0 {
		c.Analytics.SyslogPort = 5514
	}
	if c.Analytics.RawDays == 0 {
		c.Analytics.RawDays = 90
	}
	if c.Analytics.BackfillDays == 0 {
		c.Analytics.BackfillDays = 90
	}
	if c.Analytics.NextDNSProfiles == nil {
		c.Analytics.NextDNSProfiles = []string{}
	}
	if c.Analytics.SyslogSources == nil {
		c.Analytics.SyslogSources = []string{}
	}
	if len(b) > 0 && !strings.Contains(string(b), `"nextdns_all"`) {
		c.Analytics.NextDNSAll = true
	}
	if len(b) > 0 && !strings.Contains(string(b), `"lan"`) {
		c.LAN = LAN{Enabled: true, Port: 8555, TLS: true}
	}
	return s, nil
}

func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.cfg
	c.Analytics.NextDNSProfiles = append([]string{}, s.cfg.Analytics.NextDNSProfiles...)
	c.Analytics.NextDNSAccounts = append([]NextDNSAccount{}, s.cfg.Analytics.NextDNSAccounts...)
	c.Analytics.SyslogSources = append([]string{}, s.cfg.Analytics.SyslogSources...)
	c.MCP.Tokens = append([]MCPToken{}, s.cfg.MCP.Tokens...)
	c.Guest.SSIDs = append([]string{}, s.cfg.Guest.SSIDs...)
	c.UPS.Actions = append([]UPSAction{}, s.cfg.UPS.Actions...)
	return c
}

// Update changes the config under lock and saves it.
func (s *Store) Update(fn func(c *Config)) error {
	s.mu.Lock()
	fn(&s.cfg)
	b, err := json.MarshalIndent(s.cfg, "", "  ")
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return WriteFileAtomic(s.path, b, 0o600)
}

func (s *Store) Path() string { return s.path }

// WriteFileAtomic writes via a temp file + rename so a crash never leaves half a file.
func WriteFileAtomic(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// DataDir returns where HomeOwl keeps its files: $HOMEOWL_DATA, or the OS's per-user config folder.
// On first start it moves the folder of an earlier app name (Big Mama / UniFi Audit) into place.
func DataDir(override string) (string, error) {
	if override == "" {
		override = os.Getenv("HOMEOWL_DATA")
	}
	if override != "" {
		return override, os.MkdirAll(override, 0o700)
	}
	dir := userDir(AppName, AppSlug)
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		for _, l := range Legacy {
			old := userDir(l.Name, l.Slug)
			if st, err := os.Stat(old); err == nil && st.IsDir() {
				if err := os.Rename(old, dir); err == nil {
					break
				}
			}
		}
	}
	return dir, os.MkdirAll(dir, 0o700)
}

func userDir(name, slug string) string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", name)
	case "windows":
		if a := os.Getenv("APPDATA"); a != "" {
			return filepath.Join(a, name)
		}
		return filepath.Join(home, "AppData", "Roaming", name)
	default:
		if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
			return filepath.Join(x, slug)
		}
		return filepath.Join(home, ".config", slug)
	}
}

// LogDir is where the service writes its log file.
func LogDir(dataDir string) string {
	if runtime.GOOS == "darwin" && os.Getenv("HOMEOWL_DATA") == "" {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Logs", AppName)
	}
	return filepath.Join(dataDir, "logs")
}
