package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

const (
	maxTokenVerifications = 8
	maxOpenPerClient      = 2
	maxQueued             = 64
	maxQueuedPerClient    = 16
	maxQueueTime          = 20 * time.Second
	maxRejectedPerMinute  = 30
)

type verificationFlight struct {
	done    chan struct{}
	verdict tokenVerdict
	err     error
	cancel  context.CancelFunc
	waiters int
	client  string
	started time.Time
}

type verifierClientKey struct{}

func verificationUnavailable() error {
	return apiError{503, "verification_unavailable", "Could not verify the Dropbox token. Try again shortly."}
}

// verifierHasRoom keeps one client from occupying the verifier, but lets it use a verifier that is
// half empty. Callers hold authMu.
func (s *Server) verifierHasRoom(client string) bool {
	open := 0
	for _, flight := range s.authFlights {
		if client != "" && flight.client == client {
			open++
		}
	}
	total := len(s.authFlights)
	return total < maxTokenVerifications/2 || total < maxTokenVerifications && open < maxOpenPerClient
}

// queueForVerifier lets parallel uploads behind one address wait instead of failing. Callers hold authMu.
func (s *Server) queueForVerifier(client string) error {
	queued := 0
	for _, count := range s.authQueue {
		queued += count
	}
	if queued >= maxQueued {
		return verificationUnavailable()
	}
	if s.authQueue[client] >= maxQueuedPerClient {
		return tooManyRequests("Too many requests. Try again later.", 1)
	}
	s.authQueue[client]++
	return nil
}

func (s *Server) leaveVerifierQueue(client string) {
	if s.authQueue[client]--; s.authQueue[client] <= 0 {
		delete(s.authQueue, client)
	}
}

// endVerification removes flight and wakes the queue. Callers hold authMu.
func (s *Server) endVerification(digest [32]byte, flight *verificationFlight) {
	if s.authFlights[digest] == flight {
		delete(s.authFlights, digest)
		close(s.authFreed)
		s.authFreed = make(chan struct{})
	}
}

func (s *Server) verifiedToken(ctx context.Context, token string, digest [32]byte) (tokenVerdict, error) {
	if ctx.Err() != nil {
		return tokenVerdict{}, verificationUnavailable()
	}
	if verdict, cached := s.tokens.get(digest, s.now()); cached {
		return verdict, nil
	}
	flight, verdict, cached, err := s.joinVerification(ctx, token, digest)
	if cached || err != nil {
		return verdict, err
	}
	select {
	case <-ctx.Done():
		s.authMu.Lock()
		flight.waiters--
		if flight.waiters == 0 && s.authFlights[digest] == flight {
			s.endVerification(digest, flight)
			flight.cancel()
		}
		s.authMu.Unlock()
		return tokenVerdict{}, verificationUnavailable()
	case <-flight.done:
		if ctx.Err() != nil {
			return tokenVerdict{}, verificationUnavailable()
		}
		return flight.verdict, flight.err
	}
}

func (s *Server) joinVerification(ctx context.Context, token string, digest [32]byte) (*verificationFlight, tokenVerdict, bool, error) {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	client, _ := ctx.Value(verifierClientKey{}).(string)
	var expired <-chan time.Time
	for {
		if verdict, cached := s.tokens.get(digest, s.now()); cached {
			return nil, verdict, true, nil
		}
		flight := s.authFlights[digest]
		if flight == nil && s.verifierHasRoom(client) {
			var err error
			if flight, err = s.startVerification(ctx, token, digest, client); err != nil {
				return nil, tokenVerdict{}, false, err
			}
		}
		if flight != nil {
			flight.waiters++
			return flight, tokenVerdict{}, false, nil
		}
		if expired == nil {
			if err := s.queueForVerifier(client); err != nil {
				return nil, tokenVerdict{}, false, err
			}
			defer s.leaveVerifierQueue(client)
			timer := time.NewTimer(maxQueueTime)
			defer timer.Stop()
			expired = timer.C
		}
		freed, gaveUp := s.authFreed, false
		s.authMu.Unlock()
		select {
		case <-freed:
		case <-expired:
			gaveUp = true
		case <-ctx.Done():
			gaveUp = true
		}
		s.authMu.Lock()
		if gaveUp {
			return nil, tokenVerdict{}, false, verificationUnavailable()
		}
	}
}

// startVerification counts the token against its client until Dropbox accepts it. Callers hold authMu.
func (s *Server) startVerification(ctx context.Context, token string, digest [32]byte, client string) (*verificationFlight, error) {
	started := s.now()
	if client != "" {
		if retry := s.rates.register("verify:"+client, maxRejectedPerMinute, started); retry > 0 {
			return nil, tooManyRequests("Too many requests. Try again later.", retry)
		}
	}
	verifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 40*time.Second)
	flight := &verificationFlight{done: make(chan struct{}), cancel: cancel, client: client, started: started}
	s.authFlights[digest] = flight
	go s.verifyToken(verifyCtx, token, digest, flight)
	return flight, nil
}

func (s *Server) verifyToken(ctx context.Context, token string, digest [32]byte, flight *verificationFlight) {
	defer flight.cancel()
	var verdict tokenVerdict
	var err error
	outage := false
	defer func() {
		if recover() != nil {
			logRecoveredPanic("verification")
			verdict, err, outage = tokenVerdict{}, verificationUnavailable(), true
		}
		// A caller who left still counts, or inventing tokens and leaving early would be free.
		if verdict.verified || outage && !errors.Is(ctx.Err(), context.Canceled) {
			s.rates.release("verify:"+flight.client, flight.started)
		}
		s.authMu.Lock()
		defer s.authMu.Unlock()
		s.endVerification(digest, flight)
		flight.verdict, flight.err = verdict, err
		close(flight.done)
	}()
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.dropboxapi.com/2/users/get_current_account", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	var response *http.Response
	var body []byte
	response, body, err = s.fetch(request, 4*1024*1024)
	if err != nil || ctx.Err() != nil || (response.StatusCode != 200 && response.StatusCode != 400 && response.StatusCode != 401) {
		outage = err != nil || ctx.Err() != nil || response.StatusCode >= 500 || response.StatusCode == 429
		err = verificationUnavailable()
	} else {
		verdict.verified = response.StatusCode == 200
		ttl := time.Minute
		if verdict.verified {
			var account struct {
				ID string `json:"account_id"`
			}
			_ = json.Unmarshal(body, &account)
			verdict.accountID = account.ID
			if verdict.accountID == "" {
				verdict.accountID = "unknown"
			}
			ttl = s.config.DropboxTokenCacheTTL
		}
		s.tokens.put(digest, verdict, ttl, s.now())
	}
}
