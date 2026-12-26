package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// RoutesState is persisted next to the config so stale routes can be removed
// after a restart/crash.
type RoutesState struct {
	Rev      int64    `json:"rev"`
	Routes   []string `json:"routes"`
	Applied  []string `json:"applied,omitempty"`
	SyncedAt string   `json:"synced_at,omitempty"`
	Source   string   `json:"source,omitempty"`
	Error    string   `json:"error,omitempty"`
}

// FetchRoutes polls a cqlan /api/routes/<token> endpoint.
func FetchRoutes(url string, timeout time.Duration) (rev int64, routes []string, err error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	cli := &http.Client{Timeout: timeout}
	resp, err := cli.Get(url)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, nil, fmt.Errorf("route sync HTTP %d", resp.StatusCode)
	}
	var doc struct {
		Schema string   `json:"schema"`
		Rev    int64    `json:"rev"`
		Routes []string `json:"routes"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&doc); err != nil {
		return 0, nil, fmt.Errorf("decode routes: %w", err)
	}
	clean, cerr := canonList(doc.Routes)
	if cerr != nil {
		return 0, nil, fmt.Errorf("routes from server: %w", cerr)
	}
	return doc.Rev, clean, nil
}

// RouteManager applies routes to the tunnel interface and keeps the synced
// route set persisted.
type RouteManager struct {
	Iface     string
	StatePath string

	mu      sync.Mutex
	applied []string
	state   RoutesState
}

func (m *RouteManager) ipBin() string {
	if p := findCmd("ip"); p != "" {
		return p
	}
	return "ip"
}

func (m *RouteManager) load() {
	if len(m.applied) > 0 || m.StatePath == "" {
		return
	}
	b, err := os.ReadFile(m.StatePath)
	if err != nil {
		return
	}
	var st RoutesState
	if json.Unmarshal(b, &st) == nil {
		m.state = st
		m.applied = append([]string{}, st.Applied...)
	}
}

// Apply diffs the desired routes against the previously applied set and
// updates the kernel routing table.
func (m *RouteManager) Apply(routes []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.load()
	ip := m.ipBin()
	want := map[string]bool{}
	var wantList []string
	for _, r := range routes {
		if r == "" || want[r] {
			continue
		}
		want[r] = true
		wantList = append(wantList, r)
	}
	have := map[string]bool{}
	for _, r := range m.applied {
		have[r] = true
	}
	var firstErr error
	// delete routes that are no longer wanted
	for _, r := range m.applied {
		if want[r] {
			continue
		}
		if err := run(ip, "-4", "route", "del", r, "dev", m.Iface); err != nil {
			// route may already be gone; ignore ENOENT-ish failures
			if !strings.Contains(err.Error(), "No such process") && !strings.Contains(err.Error(), "Cannot find device") {
				// keep going; record only
			}
		}
	}
	// add/replace wanted routes
	for _, r := range wantList {
		if err := run(ip, "-4", "route", "replace", r, "dev", m.Iface); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	m.applied = wantList
	m.state.Applied = append([]string{}, wantList...)
	m.state.Routes = append([]string{}, wantList...)
	m.saveLocked()
	return firstErr
}

// Cleanup removes every applied route (used on uninstall/cleanup).
func (m *RouteManager) Cleanup() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.load()
	ip := m.ipBin()
	for _, r := range m.applied {
		_ = run(ip, "-4", "route", "del", r, "dev", m.Iface)
	}
	m.applied = nil
	m.state.Applied = nil
	m.saveLocked()
}

// Current returns the currently applied route set.
func (m *RouteManager) Current() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string{}, m.applied...)
}

func (m *RouteManager) SetMeta(rev int64, source, syncedAt, errText string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.Rev = rev
	m.state.Source = source
	m.state.SyncedAt = syncedAt
	m.state.Error = errText
	m.saveLocked()
}

func (m *RouteManager) Meta() RoutesState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *RouteManager) saveLocked() {
	if m.StatePath == "" {
		return
	}
	b, err := json.MarshalIndent(m.state, "", "  ")
	if err != nil {
		return
	}
	b = append(b, '\n')
	_ = os.WriteFile(m.StatePath, b, 0o600)
}
