// Package state stores runtime data that is not part of server.yaml:
// site route-sync tokens, revision counter and light subscription statistics.
package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/cqiot/cqlan/internal/config"
)

type SubStat struct {
	LastSeen    string `json:"last_seen,omitempty"`
	Hits        int64  `json:"hits"`
	LastUA      string `json:"last_ua,omitempty"`
	LastIP      string `json:"last_ip,omitempty"`
	UploadBytes int64  `json:"upload_bytes"`
}

type Data struct {
	Version     int                    `json:"version"`
	Rev         int64                  `json:"rev"`
	SiteTokens  map[string]string      `json:"site_tokens"`
	SubStats    map[string]*SubStat    `json:"sub_stats,omitempty"`
	SiteDevices map[string]*SiteDevice `json:"site_devices,omitempty"`
	UserClaims  map[string]*UserClaim  `json:"user_claims,omitempty"`
}

// Store is a concurrency-safe view of state.json.
type Store struct {
	mu    sync.Mutex
	path  string
	data  Data
	mtime time.Time
}

func New(path string) (*Store, error) {
	s := &Store{path: path}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) load() error {
	b, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			s.data = Data{Version: 1, SiteTokens: map[string]string{}, SubStats: map[string]*SubStat{}, SiteDevices: map[string]*SiteDevice{}, UserClaims: map[string]*UserClaim{}}
			return nil
		}
		return err
	}
	if fi, serr := os.Stat(s.path); serr == nil {
		s.mtime = fi.ModTime()
	}
	var d Data
	if err := json.Unmarshal(b, &d); err != nil {
		return err
	}
	if d.Version == 0 {
		d.Version = 1
	}
	if d.SiteTokens == nil {
		d.SiteTokens = map[string]string{}
	}
	if d.SubStats == nil {
		d.SubStats = map[string]*SubStat{}
	}
	if d.SiteDevices == nil {
		d.SiteDevices = map[string]*SiteDevice{}
	}
	if d.UserClaims == nil {
		d.UserClaims = map[string]*UserClaim{}
	}
	s.data = d
	return nil
}

// snapshot returns a deep copy of the data.
func (s *Store) snapshot() Data {
	out := Data{Version: s.data.Version, Rev: s.data.Rev, SiteTokens: map[string]string{}, SubStats: map[string]*SubStat{},
		SiteDevices: map[string]*SiteDevice{}, UserClaims: map[string]*UserClaim{}}
	for k, v := range s.data.SiteDevices {
		c := *v
		out.SiteDevices[k] = &c
	}
	for k, v := range s.data.UserClaims {
		c := *v
		out.UserClaims[k] = &c
	}
	for k, v := range s.data.SiteTokens {
		out.SiteTokens[k] = v
	}
	for k, v := range s.data.SubStats {
		c := *v
		out.SubStats[k] = &c
	}
	return out
}

func (s *Store) saveLocked() error {
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := config.WriteFileAtomic(s.path, b, 0o600); err != nil {
		return err
	}
	if fi, err := os.Stat(s.path); err == nil {
		s.mtime = fi.ModTime()
	}
	return nil
}

// reloadLocked re-reads state.json when another process (CLI, etc.) changed it.
func (s *Store) reloadLocked() {
	fi, err := os.Stat(s.path)
	if err != nil {
		return
	}
	if !s.mtime.IsZero() && fi.ModTime().Equal(s.mtime) {
		return
	}
	b, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var d Data
	if err := json.Unmarshal(b, &d); err != nil {
		return
	}
	if d.Version == 0 {
		d.Version = 1
	}
	if d.SiteTokens == nil {
		d.SiteTokens = map[string]string{}
	}
	if d.SubStats == nil {
		d.SubStats = map[string]*SubStat{}
	}
	if d.SiteDevices == nil {
		d.SiteDevices = map[string]*SiteDevice{}
	}
	if d.UserClaims == nil {
		d.UserClaims = map[string]*UserClaim{}
	}
	s.data = d
	s.mtime = fi.ModTime()
}

// Save persists the current state.
func (s *Store) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	return s.saveLocked()
}

// Rev returns the current route revision.
func (s *Store) Rev() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	return s.data.Rev
}

// BumpRev increments and persists the revision.
func (s *Store) BumpRev() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	s.data.Rev++
	err := s.saveLocked()
	return s.data.Rev, err
}

// EnsureSiteToken returns the existing site token or creates and persists a new one.
func (s *Store) EnsureSiteToken(site string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	if t, ok := s.data.SiteTokens[site]; ok && t != "" {
		return t, nil
	}
	t := config.GenerateToken()
	s.data.SiteTokens[site] = t
	s.data.Rev++
	return t, s.saveLocked()
}

// RotateSiteToken always creates a new token for the site.
func (s *Store) RotateSiteToken(site string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	t := config.GenerateToken()
	s.data.SiteTokens[site] = t
	s.data.Rev++
	return t, s.saveLocked()
}

// SiteToken returns the stored token for a site ("" if none).
func (s *Store) SiteToken(site string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	return s.data.SiteTokens[site]
}

// SiteByToken resolves a site token back to the site name.
func (s *Store) SiteByToken(tok string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	for name, t := range s.data.SiteTokens {
		if t == tok && tok != "" {
			return name
		}
	}
	return ""
}

// DropSiteToken removes the token of a site.
func (s *Store) DropSiteToken(site string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	if _, ok := s.data.SiteTokens[site]; !ok {
		return nil
	}
	delete(s.data.SiteTokens, site)
	s.data.Rev++
	return s.saveLocked()
}

// TokenSeen records a subscription fetch.
func (s *Store) TokenSeen(user, ua, ip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	st := s.data.SubStats[user]
	if st == nil {
		st = &SubStat{}
		s.data.SubStats[user] = st
	}
	st.Hits++
	st.LastSeen = time.Now().Format(time.RFC3339)
	st.LastUA = truncate(ua, 120)
	st.LastIP = ip
	_ = s.saveLocked()
}

// Stat returns a copy of the subscription stat for user.
func (s *Store) Stat(user string) SubStat {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	if st := s.data.SubStats[user]; st != nil {
		return *st
	}
	return SubStat{}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// DefaultPath derives the state path next to a config path when not overridden.
func DefaultPath(configPath string) string {
	if configPath == config.DefaultConfigPath {
		return config.DefaultStatePath
	}
	return filepath.Join(filepath.Dir(configPath), "state.json")
}
