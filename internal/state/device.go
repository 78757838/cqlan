package state

import (
	"crypto/subtle"
	"errors"
	"time"

	"github.com/cqiot/cqlan/internal/config"
)

// SiteDevice stores the one-time device binding of a gateway client (site).
// On first activation the client sends a one-time activation token plus an
// Ed25519 public key generated locally on the device; the rawgre server then
// requires every session to be signed by that device key.
type SiteDevice struct {
	PubKey            string `json:"pubkey,omitempty"`
	BoundAt           string `json:"bound_at,omitempty"`
	ActivationToken   string `json:"activation_token,omitempty"`
	ActivationExpires string `json:"activation_expires,omitempty"`
	LastIP            string `json:"last_ip,omitempty"`
	LastSeen          string `json:"last_seen,omitempty"`
}

// UserClaim is a one-time claim link for a personal client (Karing).
type UserClaim struct {
	Token     string `json:"token,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	Expires   string `json:"expires,omitempty"`
	UsedAt    string `json:"used_at,omitempty"`
	UsedIP    string `json:"used_ip,omitempty"`
}

var (
	ErrInvalidActivation = errors.New("activation token invalid or expired")
	ErrSiteBound         = errors.New("site already has a bound device")
	ErrClaimInvalid      = errors.New("claim link invalid or expired")
	ErrClaimUsed         = errors.New("claim link already used")
)

// Device returns a copy of the site device record (zero value if none).
func (s *Store) Device(site string) SiteDevice {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	if d := s.data.SiteDevices[site]; d != nil {
		return *d
	}
	return SiteDevice{}
}

// SiteBound reports whether the site has a bound device public key.
func (s *Store) SiteBound(site string) bool {
	return s.Device(site).PubKey != ""
}

// EnsureActivationToken returns the current pending activation token for a site,
// creating one (valid for ttl) when absent or expired. Bound sites return an error.
func (s *Store) EnsureActivationToken(site string, ttl time.Duration) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	d := s.data.SiteDevices[site]
	if d == nil {
		d = &SiteDevice{}
		s.data.SiteDevices[site] = d
	}
	if d.PubKey != "" {
		return "", ErrSiteBound
	}
	if d.ActivationToken != "" && !activationExpired(d) {
		return d.ActivationToken, nil
	}
	tok := config.GenerateToken()
	d.ActivationToken = tok
	d.ActivationExpires = time.Now().Add(ttl).Format(time.RFC3339)
	return tok, s.saveLocked()
}

func activationExpired(d *SiteDevice) bool {
	if d.ActivationExpires == "" {
		return true
	}
	t, err := time.Parse(time.RFC3339, d.ActivationExpires)
	return err != nil || time.Now().After(t)
}

// ActivateDevice binds an unbound site to the given device public key using its
// one-time activation token. The token is consumed on success.
func (s *Store) ActivateDevice(token, pubkey string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	for site, d := range s.data.SiteDevices {
		if d.PubKey != "" || d.ActivationToken == "" || activationExpired(d) {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(d.ActivationToken), []byte(token)) != 1 {
			continue
		}
		d.PubKey = pubkey
		d.BoundAt = time.Now().Format(time.RFC3339)
		d.ActivationToken = ""
		d.ActivationExpires = ""
		if err := s.saveLocked(); err != nil {
			return "", err
		}
		return site, nil
	}
	return "", ErrInvalidActivation
}

// ResetSiteDevice unbinds the current device and issues a fresh activation
// token for the next device. Returns the new token.
func (s *Store) ResetSiteDevice(site string, ttl time.Duration) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	tok := config.GenerateToken()
	s.data.SiteDevices[site] = &SiteDevice{
		ActivationToken:   tok,
		ActivationExpires: time.Now().Add(ttl).Format(time.RFC3339),
	}
	if err := s.saveLocked(); err != nil {
		return "", err
	}
	return tok, nil
}

// DropSiteDevice removes all device-binding data for a deleted site.
func (s *Store) DropSiteDevice(site string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	if _, ok := s.data.SiteDevices[site]; !ok {
		return nil
	}
	delete(s.data.SiteDevices, site)
	return s.saveLocked()
}

// NewUserClaim issues (or replaces) a one-time claim token for a user.
func (s *Store) NewUserClaim(user string, ttl time.Duration) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	tok := config.GenerateToken()
	now := time.Now()
	s.data.UserClaims[user] = &UserClaim{
		Token:     tok,
		CreatedAt: now.Format(time.RFC3339),
		Expires:   now.Add(ttl).Format(time.RFC3339),
	}
	if err := s.saveLocked(); err != nil {
		return "", err
	}
	return tok, nil
}

// UserClaimInfo returns a copy of the claim state for a user.
func (s *Store) UserClaimInfo(user string) UserClaim {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	if c := s.data.UserClaims[user]; c != nil {
		return *c
	}
	return UserClaim{}
}

func claimExpired(c *UserClaim) bool {
	if c.Expires == "" {
		return true
	}
	t, err := time.Parse(time.RFC3339, c.Expires)
	return err != nil || time.Now().After(t)
}

// PeekUserClaim validates a claim token without consuming it.
func (s *Store) PeekUserClaim(token string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	for user, c := range s.data.UserClaims {
		if c.Token == "" || subtle.ConstantTimeCompare([]byte(c.Token), []byte(token)) != 1 {
			continue
		}
		if c.UsedAt != "" {
			return user, ErrClaimUsed
		}
		if claimExpired(c) {
			return user, ErrClaimInvalid
		}
		return user, nil
	}
	return "", ErrClaimInvalid
}

// ConsumeUserClaim marks a claim token as used and returns the user name.
func (s *Store) ConsumeUserClaim(token, ip string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	for user, c := range s.data.UserClaims {
		if c.Token == "" || subtle.ConstantTimeCompare([]byte(c.Token), []byte(token)) != 1 {
			continue
		}
		if c.UsedAt != "" {
			return user, ErrClaimUsed
		}
		if claimExpired(c) {
			return user, ErrClaimInvalid
		}
		c.UsedAt = time.Now().Format(time.RFC3339)
		c.UsedIP = ip
		if err := s.saveLocked(); err != nil {
			return "", err
		}
		return user, nil
	}
	return "", ErrClaimInvalid
}
