package service

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const startupLimit = 20 * time.Minute

type ServerStatusSettings struct {
	Enabled bool `json:"enabled"`
	GateURL string `json:"gate_url"`
	Backend string `json:"backend"`
	RouteHost string `json:"route_host"`
	Mode string `json:"mode"`
	Reason string `json:"reason"`
	ETA string `json:"eta"`
}

type statusIntent struct {
	Settings ServerStatusSettings `json:"settings"`
	Expected string `json:"expected"`
	Since time.Time `json:"since"`
	AutoMaintenance bool `json:"auto_maintenance"`
}

type PublicServerStatus struct {
	Settings ServerStatusSettings `json:"settings"`
	State string `json:"state"`
	CraftyState string `json:"crafty_state"`
	BackendReady bool `json:"backend_ready"`
	GateConnected bool `json:"gate_connected"`
	FallbackTitle string `json:"fallback_title"`
	FallbackMessage string `json:"fallback_message"`
	Error string `json:"error,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

type statusController struct {
	mu sync.Mutex
	actionMu sync.Mutex
	restartInProgress bool
	intent statusIntent
	public PublicServerStatus
}

func defaultStatusSettings() ServerStatusSettings {
	return ServerStatusSettings{GateURL:"http://127.0.0.1:8080", Backend:"127.0.0.1:25566", RouteHost:"*", Mode:"auto"}
}

func (s *Service) loadServerStatus() {
	c := &s.serverStatus
	c.intent.Settings = defaultStatusSettings()
	var saved statusIntent
	if err := readJSON(filepath.Join(s.options.StateDir, "server-status.json"), &saved); err == nil {
		if err := validateStatusSettings(saved.Settings); err == nil {
			c.intent = saved
		} else {
			s.logEvent("warn", "server-status", "Ignoring invalid status settings: "+err.Error())
		}
	} else if !os.IsNotExist(err) {
		s.logEvent("warn", "server-status", "Unable to load status settings: "+err.Error())
	}
	c.public = PublicServerStatus{Settings:c.intent.Settings, State:"unknown"}
}

func (s *Service) persistStatusLocked(next statusIntent) error {
	if err := writeJSONAtomic(filepath.Join(s.options.StateDir, "server-status.json"), next); err != nil {
		return err
	}
	s.serverStatus.intent = next
	s.serverStatus.public.Settings = next.Settings
	return nil
}

func (s *Service) PublicServerStatus() PublicServerStatus {
	c := &s.serverStatus
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.public
}

func loopbackAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil { return false }
	number, err := strconv.Atoi(port)
	ip := net.ParseIP(host)
	return err == nil && number > 0 && number <= 65535 && ip != nil && ip.IsLoopback()
}

func validateStatusSettings(settings ServerStatusSettings) error {
	u, err := url.Parse(settings.GateURL)
	if err != nil || u.Scheme != "http" || !loopbackAddress(u.Host) || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("Gate URL must be an HTTP loopback address with port, e.g. http://127.0.0.1:8080")
	}
	if !loopbackAddress(settings.Backend) { return fmt.Errorf("backend must be a loopback IP and port") }
	if strings.TrimSpace(settings.RouteHost) == "" || len(settings.RouteHost) > 253 { return fmt.Errorf("route host is required") }
	switch settings.Mode { case "auto", "maintenance", "custom": default: return fmt.Errorf("invalid status mode") }
	if len([]rune(settings.Reason)) > 100 || strings.ContainsRune(settings.Reason, '§') || strings.IndexFunc(settings.Reason, unicode.IsControl) >= 0 { return fmt.Errorf("reason must be a single line of at most 100 characters without formatting codes") }
	if settings.ETA != "" {
		if _, err := time.Parse(time.RFC3339, settings.ETA); err != nil { return fmt.Errorf("ETA must be RFC3339") }
	}
	return nil
}

func (s *Service) SetPublicServerStatus(settings ServerStatusSettings) (PublicServerStatus, error) {
	if err := validateStatusSettings(settings); err != nil { return PublicServerStatus{}, err }
	c := &s.serverStatus
	c.mu.Lock()
	defer c.mu.Unlock()
	next := c.intent
	next.Settings = settings
	next.AutoMaintenance = false
	if err := s.persistStatusLocked(next); err != nil { return c.public, err }
	if !settings.Enabled { c.public = PublicServerStatus{Settings:settings, State:"unknown"} }
	return c.public, nil
}

func (s *Service) recordServerIntent(expected, reason string) {
	c := &s.serverStatus
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.intent.Settings.Enabled { return }
	next := c.intent
	next.Expected = expected
	next.Since = time.Now()
	if expected == "starting" || expected == "restarting" {
		next.Settings.Mode = "auto"
		next.Settings.Reason = ""
		next.Settings.ETA = ""
		next.AutoMaintenance = false
	}
	if err := s.persistStatusLocked(next); err != nil { s.logEvent("warn", "server-status", err.Error()) }
}

func (s *Service) beginStatusMaintenance(reason string) {
	c := &s.serverStatus
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.intent.Settings.Enabled || c.intent.Settings.Mode != "auto" { return }
	next := c.intent
	next.Settings.Mode = "maintenance"
	next.Settings.Reason = reason
	next.AutoMaintenance = true
	if err := s.persistStatusLocked(next); err != nil { s.logEvent("warn", "server-status", err.Error()) }
}

func (s *Service) RestartServer(ctx context.Context) (CraftyStatus,error) {
	c := &s.serverStatus
	c.actionMu.Lock()
	defer c.actionMu.Unlock()
	// Do not restart while an Apply/Restore/runtime change holds the existing mutation locks.
	if !s.refreshMu.TryLock() { return CraftyStatus{}, fmt.Errorf("another operation is in progress") }
	defer s.refreshMu.Unlock()
	if !s.catalogMu.TryLock() { return CraftyStatus{}, fmt.Errorf("another operation is in progress") }
	defer s.catalogMu.Unlock()
	c.mu.Lock()
	c.restartInProgress = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.restartInProgress = false; c.mu.Unlock() }()
	s.recordServerIntent("restarting", "")
	status, err := s.craftyAction(ctx, "stop_server")
	if err != nil { return status, err }
	status, err = s.craftyAction(ctx, "start_server")
	if err == nil { s.recordServerIntent("restarting", "") }
	return status, err
}

func deriveServerState(intent statusIntent, crafty CraftyStatus, ready bool, now time.Time) string {
	if ready { return "online" }
	if intent.Settings.Mode == "maintenance" { return "maintenance" }
	if intent.Settings.Mode == "custom" { return "custom" }
	if intent.Expected == "starting" || intent.Expected == "restarting" {
		if now.Sub(intent.Since) < startupLimit { return intent.Expected }
		return "unavailable"
	}
	if !crafty.Connected { return "unavailable" }
	if crafty.State == "stopped" {
		if intent.Expected == "running" { return "unavailable" }
		return "offline"
	}
	if crafty.State == "running" && intent.Expected != "running" && now.Sub(intent.Since) < startupLimit { return "starting" }
	return "unavailable"
}

func fallbackText(state string, settings ServerStatusSettings, now time.Time) (string,string,string) {
	title, detail, color := "Unavailable", "The server is temporarily unavailable.", "§c"
	switch state {
	case "starting": title,detail,color = "Starting", "Loading mods and preparing the world...", "§b"
	case "restarting": title,detail,color = "Restarting", "The server will be back shortly.", "§e"
	case "offline": title,detail,color = "Offline", "The server is currently stopped.", "§7"
	case "maintenance": title,detail,color = "Maintenance", "Maintenance in progress.", "§6"
	case "custom": title,detail,color = "Notice", "Please check back shortly.", "§e"
	}
	if state == "maintenance" || state == "custom" {
		if settings.Reason != "" { detail = settings.Reason }
		if eta,err := time.Parse(time.RFC3339,settings.ETA); err == nil && eta.After(now) {
			minutes := int((eta.Sub(now)+time.Minute-1)/time.Minute)
			detail += fmt.Sprintf(" (ETA ~%dm)",minutes)
		}
	}
	return title, detail, "§6§lFPBCraft §8- "+color+title+"\n§7"+detail
}

// RunServerStatus is independent of inventory refreshes and stops with serve.
func (s *Service) RunServerStatus(ctx context.Context) {
	ticker := time.NewTicker(5*time.Second)
	defer ticker.Stop()
	for {
		s.reconcileServerStatus(ctx)
		select { case <-ctx.Done(): return; case <-ticker.C: }
	}
}

func (s *Service) reconcileServerStatus(ctx context.Context) {
	c := &s.serverStatus
	c.mu.Lock()
	initial := c.intent
	c.mu.Unlock()
	if !initial.Settings.Enabled { return }
	probeCtx,cancel := context.WithTimeout(ctx, 4*time.Second)
	crafty := s.CraftyStatus(probeCtx)
	cancel()
	probeCtx,cancel = context.WithTimeout(ctx, 3*time.Second)
	ready := minecraftReady(probeCtx,initial.Settings.Backend)
	cancel()
	c.mu.Lock()
	defer c.mu.Unlock()
	// An admin action or settings edit supersedes observations from the old tick.
	if c.intent != initial { return }
	now := time.Now()
	next := initial
	if ready && !c.restartInProgress {
		next.Expected = "running"
		next.Since = time.Time{}
		if next.AutoMaintenance {
			next.Settings.Mode, next.Settings.Reason, next.Settings.ETA = "auto","",""
			next.AutoMaintenance = false
		}
	} else if crafty.Connected && crafty.State == "running" && (next.Expected == "" || next.Expected == "offline" || (next.Expected == "running" && c.public.CraftyState == "stopped")) {
		next.Expected, next.Since = "starting", now
	}
	var persistError string
	if next != initial {
		if err := s.persistStatusLocked(next); err != nil { persistError = err.Error(); next = initial }
	}
	state := deriveServerState(next,crafty,ready,now)
	if c.restartInProgress { state = "restarting" }
	fallbackState := state
	if ready && !c.restartInProgress {
		// A valid live ping takes precedence in Gate. Publish a neutral fallback
		// in advance so an unexpected outage is never labelled maintenance.
		fallbackState = "unavailable"
		if next.Settings.Mode != "auto" { fallbackState = next.Settings.Mode }
	}
	title,detail,motd := fallbackText(fallbackState,next.Settings,now)
	gateCtx, gateCancel := context.WithTimeout(ctx, 4*time.Second)
	err := updateGateFallback(gateCtx,next.Settings,title,motd)
	gateCancel()
	previous := c.public
	c.public = PublicServerStatus{Settings:next.Settings,State:state,CraftyState:crafty.State,BackendReady:ready,GateConnected:err==nil,FallbackTitle:title,FallbackMessage:detail,CheckedAt:now,Error:persistError}
	if err != nil { c.public.Error = err.Error() }
	if previous.State != state || previous.Error != c.public.Error {
		s.logEvent("info","server-status",state+": "+detail+" "+c.public.Error)
	}
}
