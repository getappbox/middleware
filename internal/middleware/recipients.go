package middleware

import (
	"crypto/sha256"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

const recipientPeriod = 24 * time.Hour

type recipientKey [16]byte

// recipientKeys returns one digest per different address.
func recipientKeys(addresses []string) []recipientKey {
	var keys []recipientKey
	for _, address := range addresses {
		digest := sha256.Sum256([]byte(strings.ToLower(address)))
		if key := recipientKey(digest[:16]); !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

type recipientWindow struct {
	ends  time.Time
	mails map[recipientKey]int
}

// recipientStore counts the different addresses that each Dropbox account mails in 24 hours. Mailing
// the same testers again is free, however often a team builds. It keeps digests, not addresses.
type recipientStore struct {
	mu         sync.Mutex
	accounts   map[string]*recipientWindow
	entries    int
	maxEntries int
	lastSweep  time.Time
}

// reserve counts keys for account. If that makes more than limit different addresses, nothing is
// counted and the seconds until the account starts anew are returned. release takes the mail back.
func (s *recipientStore) reserve(account string, keys []recipientKey, limit int, now time.Time) (release func(), retry int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.accounts == nil {
		s.accounts = make(map[string]*recipientWindow)
	}
	if s.maxEntries <= 0 {
		s.maxEntries = 500_000
	}
	if now.Sub(s.lastSweep) >= time.Minute {
		for name, window := range s.accounts {
			if !window.ends.After(now) {
				s.remove(name, window)
			}
		}
		s.lastSweep = now
	}
	window := s.accounts[account]
	if window != nil && !window.ends.After(now) {
		s.remove(account, window)
		window = nil
	}
	if window == nil {
		window = &recipientWindow{ends: now.Add(recipientPeriod), mails: make(map[recipientKey]int)}
	}
	added := 0
	for _, key := range keys {
		if window.mails[key] == 0 {
			added++
		}
	}
	if added > 0 && (len(window.mails)+added > limit || s.entries+added > s.maxEntries) {
		return nil, max(1, int(math.Ceil(window.ends.Sub(now).Seconds())))
	}
	s.accounts[account] = window
	s.entries += added
	for _, key := range keys {
		window.mails[key]++
	}
	return func() { s.release(account, window, keys) }, 0
}

func (s *recipientStore) release(account string, window *recipientWindow, keys []recipientKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.accounts[account] != window {
		return
	}
	for _, key := range keys {
		if window.mails[key]--; window.mails[key] <= 0 {
			delete(window.mails, key)
			s.entries--
		}
	}
	if len(window.mails) == 0 {
		delete(s.accounts, account)
	}
}

func (s *recipientStore) remove(account string, window *recipientWindow) {
	s.entries -= len(window.mails)
	delete(s.accounts, account)
}
