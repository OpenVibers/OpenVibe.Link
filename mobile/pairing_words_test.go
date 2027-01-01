package mobile

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type noticeTransport func(*http.Request) (*http.Response, error)

func (f noticeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPhonePairingWordsBeforeDevice(t *testing.T) {
	const notice = `{"text":"Use your internet.","links":[{"switch":"internet","text":"your internet","href":"https://openvibe.link/#browsing"}]}`
	saved := http.DefaultTransport
	defer func() { http.DefaultTransport = saved }()
	calls := 0
	http.DefaultTransport = noticeTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != "https://openvibe.network/api/v1/machines/pairing-words" {
			t.Fatal("unexpected phone request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(notice)), Header: http.Header{}}, nil
	})
	if PairingWords("https://fixture.invalid") != "" || calls != 0 {
		t.Fatal("a custom build must not contact the public service")
	}
	if PairingWords("https://openvibe.network") != notice || calls != 1 {
		t.Fatal("expected public words and browsing link before pairing")
	}
}
