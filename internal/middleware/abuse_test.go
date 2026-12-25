package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"howett.net/plist"
)

// countingServer answers every provider and counts the requests per host.
func countingServer(t *testing.T) (*Server, map[string]*atomic.Int32) {
	t.Helper()
	calls := map[string]*atomic.Int32{"api.dropboxapi.com": {}, "api.mailgun.net": {}}
	return testServer(t, func(r *http.Request) (*http.Response, error) {
		calls[r.URL.Hostname()].Add(1)
		if r.URL.Hostname() != "api.dropboxapi.com" {
			return reply(200, `{"id":"<msg-id>"}`)
		}
		switch token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); {
		case strings.HasPrefix(token, "invented"):
			return reply(401, `{}`)
		case strings.HasPrefix(token, "no-account"):
			return reply(200, `{}`)
		case strings.HasPrefix(token, "refreshed-"):
			return reply(200, `{"account_id":"dbid:`+strings.TrimPrefix(token, "refreshed-")+`"}`)
		default:
			return reply(200, `{"account_id":"dbid:`+token+`"}`)
		}
	}), calls
}

func sendMail(s *Server, token, address string, change func(map[string]any)) *httptest.ResponseRecorder {
	fields := map[string]any{"name": "MyApp", "version": "2.0", "build": "42", "to": []string{"a@b.com"}, "installURL": "https://appbox.me/x1"}
	if change != nil {
		change(fields)
	}
	data, _ := json.Marshal(fields)
	r := httptest.NewRequest("POST", "/api/v1/mail/send", strings.NewReader(string(data)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-AppBox-Client-Token", "test-client-token")
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-Forwarded-For", address)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestMailAcceptsOnlyOwnLinks(t *testing.T) {
	accepted := []string{"https://appbox.me/x1", "HTTPS://AppBox.me/x1", "https://appbox.me:443/x1", "https://getappbox.com"}
	var fixture struct {
		Links []struct {
			InstallURL string `json:"installURL"`
		} `json:"links"`
	}
	if err := json.Unmarshal(storageFixture, &fixture); err != nil || len(fixture.Links) == 0 {
		t.Fatal("no shared install links", err)
	}
	for _, link := range fixture.Links {
		accepted = append(accepted, link.InstallURL)
	}
	for index, link := range accepted {
		s, calls := countingServer(t)
		assertStatus(t, sendMail(s, "a", fmt.Sprintf("198.51.100.%d", index), func(f map[string]any) { f["installURL"] = link }), 200, "")
		if calls["api.mailgun.net"].Load() != 1 {
			t.Error("not sent", link)
		}
	}
	for _, link := range []string{
		"", "appbox.me/x1", "//appbox.me/x1", "http://appbox.me/x1", "javascript:alert(1)", "https://evil.test/", "https://evil.test/?u=https://appbox.me/x1",
		"https://appbox.me.evil.test/x1", "https://evilappbox.me/x1", "https://appbox.me@evil.test/x1", "https://appbox.me:x@evil.test/", `https://evil.test\@appbox.me/x1`,
		"https://appbox.me:8443/x1", "https://appbox.me./x1", "https://appbox.me/x1 https://evil.test", "https://appbox.me/x1\nhttps://evil.test", "https://appbox.me/x>https://evil.test", "https://appbox.me/x<https://evil.test", `https://appbox.me/x"https://evil.test`, "https://install.getappbox.com/cors?url=https%3A%2F%2Fwww.dropbox.com%2Flogin",
	} {
		s, calls := countingServer(t)
		assertStatus(t, sendMail(s, "a", "198.51.100.1", func(f map[string]any) { f["installURL"] = link }), 400, "invalid_url")
		if calls["api.mailgun.net"].Load() != 0 {
			t.Error("sent", link)
		}
	}
}

func TestMailTitleStaysOneShortLine(t *testing.T) {
	var subject string
	s := testServer(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "api.mailgun.net" {
			_ = r.ParseForm()
			subject = r.Form.Get("subject")
		}
		return reply(200, `{"account_id":"a"}`)
	})
	for name, want := range map[string]string{
		"Müller & Söhne 👩‍💻":               "Müller & Söhne 👩‍💻 2.0 (42) is ready to test",
		" Account locked\r\n\r\n\tBcc: x ": "Account locked Bcc: x 2.0 (42) is ready to test",
		strings.Repeat("ü", 200):           strings.Repeat("ü", 200) + " 2.0 (42) is ready to test",
		strings.Repeat("ü", 201):           strings.Repeat("ü", 199) + "… 2.0 (42) is ready to test",
	} {
		subject = ""
		assertStatus(t, sendMail(s, "a", "198.51.100.1", func(f map[string]any) { f["name"] = name }), 200, "")
		if subject != want {
			t.Errorf("subject %q, expected %q", subject, want)
		}
	}
	for _, field := range []string{"name", "version", "build"} {
		subject = ""
		assertStatus(t, sendMail(s, "a", "198.51.100.2", func(f map[string]any) { f[field] = "Sign in at https://evil.test" }), 400, "invalid_body")
		if subject != "" {
			t.Error("sent a link in", field)
		}
	}
}

// people makes count different addresses, starting with number first.
func people(first, count int) func(map[string]any) {
	return func(f map[string]any) {
		var to []string
		for index := range count {
			to = append(to, fmt.Sprintf("tester%d@b.com", first+index))
		}
		f["to"] = to
	}
}

func TestOnlyDifferentRecipientsCountPerPublisherAndDay(t *testing.T) {
	s, calls := countingServer(t)
	s.config.MailRecipientsPerDay = 150
	now := time.Now()
	s.now = func() time.Time { return now }
	for build := range 200 {
		assertStatus(t, sendMail(s, "one", fmt.Sprintf("198.51.100.%d", build), people(0, 100)), 200, "")
	}
	now = now.Add(time.Hour)
	blocked := sendMail(s, "one", "203.0.113.1", people(100, 51))
	assertStatus(t, blocked, 429, "rate_limited")
	if blocked.Header().Get("Retry-After") != strconv.Itoa(23*60*60) {
		t.Fatal(blocked.Header())
	}
	assertStatus(t, sendMail(s, "one", "203.0.113.1", people(90, 60)), 200, "")
	assertStatus(t, sendMail(s, "one", "203.0.113.1", people(150, 1)), 429, "rate_limited")
	assertStatus(t, sendMail(s, "one", "203.0.113.1", people(149, 2)), 429, "rate_limited")
	assertStatus(t, sendMail(s, "refreshed-one", "203.0.113.9", people(150, 1)), 429, "rate_limited")
	assertStatus(t, sendMail(s, "refreshed-one", "203.0.113.9", people(0, 1)), 200, "")
	assertStatus(t, sendMail(s, "one", "203.0.113.1", people(50, 100)), 200, "")
	assertStatus(t, sendMail(s, "one", "203.0.113.1", func(f map[string]any) { f["to"] = []string{"TESTER1@B.com", "tester1@b.com"} }), 200, "")
	assertStatus(t, sendMail(s, "two", "203.0.113.2", people(0, 100)), 200, "")
	assertStatus(t, sendMail(s, "no-account", "203.0.113.3", people(0, 100)), 200, "")
	assertStatus(t, sendMail(s, "no-account", "203.0.113.3", people(100, 51)), 429, "rate_limited")
	assertStatus(t, sendMail(s, "no-account-2", "203.0.113.3", people(100, 100)), 200, "")
	now = now.Add(23 * time.Hour)
	assertStatus(t, sendMail(s, "one", "203.0.113.1", people(500, 100)), 200, "")
	if calls["api.mailgun.net"].Load() != 208 {
		t.Fatal("mails sent:", calls["api.mailgun.net"].Load())
	}
	s.config.MailRecipientsPerDay = 0
	assertStatus(t, sendMail(s, "one", "203.0.113.4", people(1000, 100)), 200, "")
	assertStatus(t, sendMail(s, "one", "203.0.113.4", people(2000, 100)), 200, "")
	s.config.MailRecipientsPerDay = 50
	assertStatus(t, sendMail(s, "small", "203.0.113.5", people(0, 51)), 400, "invalid_recipients")
	assertStatus(t, sendMail(s, "small", "203.0.113.5", people(0, 50)), 200, "")
}

func TestRecipientStoreStaysBoundedAndForgets(t *testing.T) {
	now := time.Now()
	s := recipientStore{maxEntries: 5}
	keys := func(first, count int) []recipientKey {
		fields := map[string]any{}
		people(first, count)(fields)
		return recipientKeys(fields["to"].([]string))
	}
	take := func(account string, first, count int) (func(), int) {
		return s.reserve(account, keys(first, count), 100, now)
	}
	take("a", 0, 3)
	if _, retry := take("b", 0, 3); retry != 24*60*60 || len(s.accounts) != 1 || s.entries != 3 {
		t.Fatal("a full store took more", retry, s.entries)
	}
	if _, retry := take("a", 0, 3); retry != 0 {
		t.Fatal("a full store blocked known testers", retry)
	}
	undoFirst, _ := take("b", 0, 2)
	undoSecond, _ := take("b", 0, 1)
	undoFirst()
	if len(s.accounts["b"].mails) != 1 || s.entries != 4 {
		t.Fatal("a refused mail uncounted an address that another mail reached", s.entries)
	}
	undoSecond()
	if len(s.accounts) != 1 || s.entries != 3 {
		t.Fatal(len(s.accounts), s.entries)
	}
	undoOld, _ := take("a", 0, 1)
	now = now.Add(recipientPeriod)
	take("c", 0, 1)
	if len(s.accounts) != 1 || s.entries != 1 {
		t.Fatal("ended windows stayed", len(s.accounts), s.entries)
	}
	undoLast, _ := take("a", 0, 1)
	undoOld()
	if len(s.accounts["a"].mails) != 1 || s.entries != 2 {
		t.Fatal("an old mail changed the new window", s.entries)
	}
	now = now.Add(recipientPeriod)
	take("a", 0, 1)
	undoLast()
	if len(s.accounts) != 1 || len(s.accounts["a"].mails) != 1 || s.entries != 1 {
		t.Fatal("the only mail of an old window changed the new one", s.entries)
	}
	var group sync.WaitGroup
	for index := range 50 {
		group.Go(func() {
			if undo, retry := take("a", index%3, 1); retry == 0 {
				undo()
			}
		})
	}
	group.Wait()
	if s.entries != 1 {
		t.Fatal(s.entries)
	}
}

func TestLeavingAfterTheMailWasSentStillCounts(t *testing.T) {
	sent := 0
	var leave context.CancelFunc
	s := testServer(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "api.dropboxapi.com" {
			return reply(200, `{"account_id":"a"}`)
		}
		sent++
		leave()
		return nil, r.Context().Err()
	})
	s.config.MailRecipientsPerDay = 3
	for index := range 10 {
		fields := map[string]any{"name": "A", "version": "1", "build": "1", "installURL": "https://appbox.me/x1"}
		people(index, 1)(fields)
		data, _ := json.Marshal(fields)
		r := httptest.NewRequest("POST", "/api/v1/mail/send", strings.NewReader(string(data)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-AppBox-Client-Token", "test-client-token")
		r.Header.Set("Authorization", "Bearer token")
		ctx, cancel := context.WithCancel(r.Context())
		leave = cancel
		s.ServeHTTP(httptest.NewRecorder(), r.WithContext(ctx))
		cancel()
	}
	if sent != 3 {
		t.Fatal("mails sent:", sent)
	}
}

func TestMailsThatNobodyGotDoNotCount(t *testing.T) {
	mailgun := func() (*http.Response, error) { return reply(503, `{}`) }
	s := testServer(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "api.mailgun.net" {
			return mailgun()
		}
		return reply(200, `{"account_id":"a"}`)
	})
	s.config.MailRecipientsPerDay = 3
	three := func(f map[string]any) { f["to"] = []string{"a@b.com", "b@b.com", "c@b.com"} }
	for range 3 {
		assertStatus(t, sendMail(s, "a", "198.51.100.1", three), 502, "mail_provider_error")
	}
	mailgun = func() (*http.Response, error) { return nil, errors.New("offline") }
	assertStatus(t, sendMail(s, "a", "198.51.100.1", three), 502, "mail_provider_error")
	mailgun = func() (*http.Response, error) { return reply(200, `{}`) }
	assertStatus(t, sendMail(s, "a", "198.51.100.1", people(0, 3)), 200, "")
	assertStatus(t, sendMail(s, "a", "198.51.100.1", three), 429, "rate_limited")
}

func TestMailLinksFollowTheService(t *testing.T) {
	own := []string{"https://appbox.me:443", "https://web.getappbox.com:443", "https://getappbox.com:443"}
	for _, tc := range []struct {
		allowed, links, page string
		want                 []string
	}{
		{"", "", "", own},
		{"", "https://link.example.com/yourls-api.php", "https://web.example.com", append(slices.Clone(own), "https://link.example.com:443", "https://web.example.com:443")},
		{"", "http://yourls/yourls-api.php", "https://web.example.com:8443/install", append(slices.Clone(own), "http://yourls:80", "https://yourls:443", "https://web.example.com:8443", "https://web.example.com:443")},
		{" a.test, B.test:8443 ,http://c.test,, bad host ", "https://link.example.com/x", "", []string{"https://a.test:443", "https://b.test:8443", "http://c.test:80"}},
	} {
		t.Setenv("MAIL_LINK_ALLOWED_HOSTS", tc.allowed)
		t.Setenv("YOURLS_API_URL", tc.links)
		t.Setenv("SHORTLINK_TARGET_BASE", tc.page)
		if got := New(ConfigFromEnvironment(), nil).mailOrigins; !slices.Equal(got, tc.want) {
			t.Errorf("%+v: %q", tc, got)
		}
	}
}

func TestMailAcceptsLinksFromTheOwnShortener(t *testing.T) {
	for _, short := range []string{"https://short.example.com/x1", "http://short.example.com/x1", "https://short.example.com:8443/x1"} {
		for _, explicit := range []bool{false, true} {
			config := testConfig()
			config.YOURLSAPIURL = "http://yourls/yourls-api.php"
			if explicit {
				config.MailLinkHosts = []string{"appbox.me"}
			}
			s := New(config, clientFunc(func(r *http.Request) (*http.Response, error) {
				return reply(200, `{"account_id":"a","shorturl":"`+short+`"}`)
			}))
			mail := func(link string) *httptest.ResponseRecorder {
				return sendMail(s, "a", "198.51.100.1", func(f map[string]any) { f["installURL"] = link })
			}
			assertStatus(t, mail(short), 400, "invalid_url")
			assertStatus(t, perform(s, "POST", "/api/v1/shorten", "full", shortenBody()), 200, "")
			if explicit {
				assertStatus(t, mail(short), 400, "invalid_url")
				continue
			}
			assertStatus(t, mail(short), 200, "")
			assertStatus(t, mail("https://evil.test/x1"), 400, "invalid_url")
			assertStatus(t, mail("https://short.example.com:9443/x1"), 400, "invalid_url")
			assertStatus(t, mail("https://appbox.me/x1"), 200, "")
		}
	}
}

// ask stops right after the authentication, because the body is empty.
func ask(s *Server, token, address string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/v1/shorten", strings.NewReader("{}"))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-AppBox-Client-Token", "test-client-token")
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-Forwarded-For", address)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestInventedTokensStopAtTheBudget(t *testing.T) {
	s, calls := countingServer(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	asked := func() int32 { return calls["api.dropboxapi.com"].Load() }
	for index := range 2 * maxRejectedPerMinute {
		assertStatus(t, ask(s, fmt.Sprint("office-member-", index), fmt.Sprintf("198.51.100.%d", index%2+1)), 400, "invalid_body")
	}
	before := asked()
	for index := range maxRejectedPerMinute {
		assertStatus(t, ask(s, fmt.Sprint("invented", index), "198.51.100.1"), 401, "invalid_dropbox_token")
	}
	for index := range 20 {
		blocked := ask(s, fmt.Sprint("invented-more", index), "198.51.100.1")
		assertStatus(t, blocked, 429, "rate_limited")
		if blocked.Header().Get("Retry-After") != "60" {
			t.Fatal(blocked.Header())
		}
	}
	if asked()-before != maxRejectedPerMinute {
		t.Fatal("Dropbox was asked", asked()-before)
	}
	assertStatus(t, sendMail(s, "office-member-0", "198.51.100.1", nil), 200, "")
	assertStatus(t, ask(s, "stranger", "198.51.100.7"), 400, "invalid_body")
	before = asked()
	for index := range 50 {
		ask(s, fmt.Sprint("invented-v6-", index), fmt.Sprintf("2001:db8:1:2:%x::%x", index, index+1))
	}
	if asked()-before != maxRejectedPerMinute {
		t.Fatal("one IPv6 network asked Dropbox", asked()-before)
	}
	assertStatus(t, ask(s, "neighbour", "2001:db8:2:2::1"), 400, "invalid_body")
	now = now.Add(time.Minute)
	assertStatus(t, ask(s, "invented-later", "198.51.100.1"), 401, "invalid_dropbox_token")
}

// slowDropbox answers after delay and accepts every token that does not start with "invented".
func slowDropbox(t *testing.T, delay time.Duration, busiest *atomic.Int32) *Server {
	var open atomic.Int32
	return testServer(t, func(r *http.Request) (*http.Response, error) {
		if now := open.Add(1); now > busiest.Load() {
			busiest.Store(now)
		}
		defer open.Add(-1)
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer invented") {
			return reply(401, `{}`)
		}
		return reply(200, `{"account_id":"a"}`)
	})
}

// askTogether sends one request per token at the same moment and counts the answers.
func askTogether(s *Server, address, prefix string, count int) map[int]int {
	codes := map[int]int{}
	var group sync.WaitGroup
	var mu sync.Mutex
	for index := range count {
		group.Go(func() {
			code := ask(s, fmt.Sprint(prefix, index), address).Code
			mu.Lock()
			defer mu.Unlock()
			codes[code]++
		})
	}
	group.Wait()
	return codes
}

func TestParallelUploadsBehindOneAddressAllPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var busiest atomic.Int32
		s := slowDropbox(t, 500*time.Millisecond, &busiest)
		const jobs = maxTokenVerifications/2 + maxQueuedPerClient
		if codes := askTogether(s, "198.51.100.1", "job", jobs); codes[400] != jobs {
			t.Fatal("valid uploads were refused", codes)
		}
		if busiest.Load() != maxTokenVerifications/2 {
			t.Fatal("one client had", busiest.Load(), "tokens checked at once")
		}
		if codes := askTogether(s, "198.51.100.1", "more", jobs+3); codes[429] != 3 {
			t.Fatal("the queue of one client has no end", codes)
		}
		if len(s.authQueue) != 0 || len(s.authFlights) != 0 {
			t.Fatal("the queue was not emptied", s.authQueue)
		}
	})
}

func TestOneClientCannotOccupyTheVerifier(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var busiest atomic.Int32
		s := slowDropbox(t, 9*time.Second, &busiest)
		go askTogether(s, "198.51.100.1", "invented", 10)
		synctest.Wait()
		asked := time.Now()
		if codes := askTogether(s, "198.51.100.2", "valid", 2); codes[400] != 2 || time.Since(asked) != 9*time.Second {
			t.Fatal("another client had to wait", codes, time.Since(asked))
		}
		if busiest.Load() != maxTokenVerifications/2+maxOpenPerClient {
			t.Fatal(busiest.Load())
		}
		time.Sleep(2 * time.Minute)
	})
}

func TestParallelUploadsSurviveASlowDropbox(t *testing.T) {
	for _, delay := range []time.Duration{time.Second, 6 * time.Second, 15 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			var busiest atomic.Int32
			if codes := askTogether(slowDropbox(t, delay, &busiest), "198.51.100.1", "job", maxTokenVerifications); codes[400] != maxTokenVerifications {
				t.Fatal(delay, codes)
			}
		})
	}
}

func TestOneIPv6SiteCannotOccupyTheVerifier(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var busiest atomic.Int32
		s := slowDropbox(t, 200*time.Millisecond, &busiest)
		for index := range 200 {
			go ask(s, fmt.Sprint("invented", index), fmt.Sprintf("2001:db8:1:%x::1", index))
		}
		synctest.Wait()
		if codes := askTogether(s, "198.51.100.1", "valid", 2); codes[400] != 2 {
			t.Fatal("a site with many networks blocked another client", codes)
		}
		time.Sleep(time.Minute)
	})
}

func TestTheWholeQueueHasAnEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var busiest atomic.Int32
		s := slowDropbox(t, 30*time.Second, &busiest)
		for index := range maxTokenVerifications + maxQueued {
			go ask(s, fmt.Sprint("client", index), fmt.Sprintf("198.51.100.%d", index))
		}
		synctest.Wait()
		asked := time.Now()
		assertStatus(t, ask(s, "late", "203.0.113.1"), 503, "verification_unavailable")
		if time.Since(asked) != 0 || busiest.Load() != maxTokenVerifications {
			t.Fatal(time.Since(asked), busiest.Load())
		}
		time.Sleep(2 * time.Minute)
	})
}

func TestALeavingCallerMakesRoomAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var busiest atomic.Int32
		s := slowDropbox(t, 15*time.Second, &busiest)
		ctx, leave := context.WithCancel(context.WithValue(t.Context(), verifierClientKey{}, "198.51.100.1"))
		for index := range maxTokenVerifications / 2 {
			go func() { _, _ = s.verifiedToken(ctx, "left", [32]byte{byte(index)}) }()
		}
		synctest.Wait()
		asked := time.Now()
		time.AfterFunc(time.Second, leave)
		assertStatus(t, ask(s, "next", "198.51.100.1"), 400, "invalid_body")
		if time.Since(asked) != 16*time.Second {
			t.Fatal(time.Since(asked))
		}
	})
}

// A real connection, because only the HTTP server can notice that a caller left.
func TestDisconnectedCallersLeaveTheQueue(t *testing.T) {
	hold := make(chan struct{})
	s := testServer(t, func(r *http.Request) (*http.Response, error) {
		select {
		case <-hold:
			return reply(200, `{"account_id":"a"}`)
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})
	server := httptest.NewServer(s)
	defer server.Close()
	defer close(hold)
	ctx, leave := context.WithCancel(t.Context())
	var group sync.WaitGroup
	for index := range maxTokenVerifications/2 + 5 {
		group.Go(func() {
			r, _ := http.NewRequestWithContext(ctx, "POST", server.URL+"/api/v1/shorten", strings.NewReader(`{"url":"x"}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-AppBox-Client-Token", "test-client-token")
			r.Header.Set("Authorization", fmt.Sprint("Bearer job", index))
			if response, err := http.DefaultClient.Do(r); err == nil {
				response.Body.Close()
			}
		})
	}
	sizes := func() (int, int) {
		s.authMu.Lock()
		defer s.authMu.Unlock()
		queued := 0
		for _, count := range s.authQueue {
			queued += count
		}
		return len(s.authFlights), queued
	}
	until := func(flights, queued int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			open, waiting := sizes()
			if open == flights && waiting == queued {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("open", open, "waiting", waiting)
			}
		}
	}
	until(maxTokenVerifications/2, 5)
	leave()
	group.Wait()
	until(0, 0)
}

func TestBodiesArriveUnchangedAfterVerification(t *testing.T) {
	for size, want := range map[int]int{100: 200, requestBodyLimit: 200, requestBodyLimit + 1: 413, 5 * requestBodyLimit: 413} {
		for _, cached := range []bool{false, true} {
			s, _ := countingServer(t)
			if cached {
				ask(s, "a", "198.51.100.1")
			}
			body := `{"name":"MyApp","version":"2.0","build":"42","to":["a@b.com"],"installURL":"https://appbox.me/x1"`
			body += strings.Repeat(" ", max(0, size-len(body)-1)) + "}"
			r := httptest.NewRequest("POST", "/api/v1/mail/send", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-AppBox-Client-Token", "test-client-token")
			r.Header.Set("Authorization", "Bearer a")
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != want {
				t.Errorf("%d bytes, cached %v: %d, expected %d", size, cached, w.Code, want)
			}
		}
	}
}

func TestWaitingForTheVerifierEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var busiest atomic.Int32
		s := slowDropbox(t, 30*time.Second, &busiest)
		go askTogether(s, "198.51.100.1", "slow", maxTokenVerifications/2)
		synctest.Wait()
		asked := time.Now()
		assertStatus(t, ask(s, "late", "198.51.100.1"), 503, "verification_unavailable")
		if time.Since(asked) != maxQueueTime {
			t.Fatal(time.Since(asked))
		}
		ctx, leave := context.WithTimeout(context.WithValue(t.Context(), verifierClientKey{}, "198.51.100.1"), time.Second)
		defer leave()
		asked = time.Now()
		if _, err := s.verifiedToken(ctx, "left", [32]byte{1}); err == nil || time.Since(asked) != time.Second || len(s.authQueue) != 0 {
			t.Fatal("a caller who left stayed in the queue", err, s.authQueue)
		}
		time.Sleep(time.Minute)
	})
}

func TestDropboxOutageDoesNotCountAsInventedTokens(t *testing.T) {
	outage := func() (*http.Response, error) { return reply(503, `{}`) }
	online := false
	s := testServer(t, func(r *http.Request) (*http.Response, error) {
		if online {
			return reply(200, `{"account_id":"a"}`)
		}
		return outage()
	})
	for index := range 3 * maxRejectedPerMinute {
		if index == maxRejectedPerMinute {
			outage = func() (*http.Response, error) { return nil, errors.New("offline") }
		}
		assertStatus(t, ask(s, "valid", "198.51.100.1"), 503, "verification_unavailable")
	}
	online = true
	assertStatus(t, ask(s, "valid", "198.51.100.1"), 400, "invalid_body")
}

func TestUnusualRepliesFromDropboxAreNotFree(t *testing.T) {
	for status, asked := range map[int]int{403: maxRejectedPerMinute, 431: maxRejectedPerMinute, 429: 2 * maxRejectedPerMinute, 500: 2 * maxRejectedPerMinute} {
		calls := 0
		s := testServer(t, func(*http.Request) (*http.Response, error) { calls++; return reply(status, `{}`) })
		assertStatus(t, ask(s, "first", "198.51.100.1"), 503, "verification_unavailable")
		for index := range 2*maxRejectedPerMinute - 1 {
			ask(s, fmt.Sprint("more", index), "198.51.100.1")
		}
		if calls != asked {
			t.Errorf("%d: Dropbox was asked %d times, expected %d", status, calls, asked)
		}
	}
}

func TestLeavingEarlyDoesNotMakeInventedTokensFree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var busiest, asked atomic.Int32
		s := slowDropbox(t, time.Second, &busiest)
		inner := s.client
		s.client = clientFunc(func(r *http.Request) (*http.Response, error) { asked.Add(1); return inner.Do(r) })
		for index := range 2 * maxRejectedPerMinute {
			ctx, leave := context.WithTimeout(context.WithValue(t.Context(), verifierClientKey{}, "198.51.100.1"), time.Millisecond)
			_, _ = s.verifiedToken(ctx, "invented", [32]byte{byte(index)})
			leave()
			synctest.Wait()
		}
		if asked.Load() != maxRejectedPerMinute {
			t.Fatal("Dropbox was asked", asked.Load())
		}
	})
}

func TestRateReleaseIgnoresAnEndedWindow(t *testing.T) {
	now := time.Now()
	var s rateStore
	s.register("client", 1, now)
	s.register("client", 1, now.Add(time.Minute))
	s.release("client", now)
	if s.register("client", 1, now.Add(time.Minute)) == 0 {
		t.Fatal("an old registration was taken from the new window")
	}
	s.release("client", now.Add(time.Minute))
	if s.register("client", 1, now.Add(time.Minute)) != 0 {
		t.Fatal("the registration was not taken back")
	}
	s.release("nobody", now)
}

func TestRouteLimitsCountIPv6ByNetwork(t *testing.T) {
	s := testServer(t, nil)
	get := func(address string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/api/v1/config", nil)
		r.Header.Set("X-AppBox-Client-Token", "test-client-token")
		r.Header.Set("X-Forwarded-For", address)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	for index := range 120 {
		assertStatus(t, get(fmt.Sprintf("2001:db8:1:2::%x", index+1)), 200, "")
	}
	assertStatus(t, get("2001:db8:1:2::ffff"), 429, "rate_limited")
	assertStatus(t, get("2001:db8:1:3::1"), 200, "")
}

func TestRateAddressGroupsOnlyIPv6(t *testing.T) {
	for address, want := range map[string]string{
		"198.51.100.7": "198.51.100.7", "::ffff:198.51.100.7": "::ffff:198.51.100.7", "2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64", "2001:db8:1:2::1": "2001:db8:1:2::/64", "fe80::1%en0": "fe80::/64", "unknown": "unknown",
	} {
		if got := rateAddress(address, 64); got != want {
			t.Errorf("%s: %s, expected %s", address, got, want)
		}
	}
	if got := rateAddress("2001:db8:1:2::1", 48); got != "2001:db8:1::/48" {
		t.Error(got)
	}
}

func TestProxiedFilesNeverOpenAsPages(t *testing.T) {
	const page = `<html xmlns="http://www.w3.org/1999/xhtml"><title>Dropbox - Log in</title><script>alert(1)</script></html>`
	const text, download = "text/plain; charset=utf-8", "application/octet-stream"
	cors, info, install := "/cors?url="+url.QueryEscape("https://www.dropbox.com/scl/fi/a/x?raw=1"), "/appinfo/scl/fi/a/appinfo.json", "/install/scl/fi/a/manifest.plist"
	for _, tc := range []struct {
		want  string
		types []string
	}{
		{text, []string{"text/html"}}, {"text/plain; charset=iso-8859-1", []string{"text/html; charset=iso-8859-1"}}, {text, []string{"TEXT/HTML"}}, {download, []string{"text/html; charset"}},
		{text, []string{"image/svg+xml"}}, {text, []string{"application/xhtml+xml"}}, {text, []string{"application/xml"}}, {text, []string{"text/xml"}}, {text, []string{"text/xsl"}}, {text, []string{"text/css"}},
		{download, []string{"application/pdf"}}, {download, []string{"application/javascript"}}, {download, []string{"multipart/x-mixed-replace; boundary=x"}}, {download, []string{"video/mp4"}},
		{download, nil}, {download, []string{""}}, {download, []string{"image/png, text/html"}}, {download, []string{"image/png; x=y, text/html"}}, {download, []string{"image/png", "text/html"}},
		{"application/json", []string{"application/json"}}, {"application/json; charset=utf-8", []string{"application/json; charset=utf-8; x=y"}}, {"application/problem+json", []string{"application/problem+json"}},
		{"image/png", []string{"image/png"}}, {text, []string{"text/plain; charset=utf-8"}}, {"text/plain", []string{"text/plain"}}, {"application/binary", []string{"application/binary"}},
	} {
		for _, route := range []string{cors, info, install} {
			s := testServer(t, func(*http.Request) (*http.Response, error) {
				response, _ := reply(200, page)
				response.Header = http.Header{"Content-Type": tc.types}
				return response, nil
			})
			w := perform(s, "GET", route, "", nil)
			if route == install && len(tc.types) == 1 && strings.HasPrefix(strings.ToLower(tc.types[0]), "text/html") {
				assertStatus(t, w, 502, "")
				continue
			}
			assertStatus(t, w, 200, "")
			if got := w.Header().Values("Content-Type"); len(got) != 1 || got[0] != tc.want {
				t.Errorf("%s %q: %q, expected %q", route, tc.types, got, tc.want)
			}
			if w.Body.String() != page {
				t.Errorf("%s %q changed the file", route, tc.types)
			}
			if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
				t.Errorf("%s %q is not confined: %v", route, tc.types, w.Header())
			}
		}
	}
}

func TestOnlyARewrittenManifestIsXML(t *testing.T) {
	data, err := plist.Marshal(manifestValue(), plist.XMLFormat)
	if err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]string{string(data): "application/xml", strings.Replace(string(data), "assets", "other", 1): "text/plain; charset=utf-8"} {
		s := testServer(t, func(*http.Request) (*http.Response, error) {
			response, _ := reply(200, body)
			response.Header.Set("Content-Type", "application/xml")
			return response, nil
		})
		w := perform(s, "GET", "/install/scl/fi/a/manifest.plist", "", nil)
		assertStatus(t, w, 200, "")
		if w.Header().Get("Content-Type") != want || w.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("%v, expected %s", w.Header(), want)
		}
	}
}
