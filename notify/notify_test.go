package notify

import (
	"testing"

	"github.com/esiqveland/notify"
)

// fakeServer is a notification server with fixed capabilities.
type fakeServer struct {
	notify.Notifier
	caps []string
	body string
	ms   int64
}

func (f *fakeServer) GetCapabilities() ([]string, error) { return f.caps, nil }

func (f *fakeServer) SendNotification(n notify.Notification) (uint32, error) {
	f.body, f.ms = n.Body, n.ExpireTimeout.Milliseconds()
	return 1, nil
}

func TestTextIsNotTakenForMarkup(t *testing.T) {
	const text = `Can't say "a < b" & <b>leave</b>`
	tests := []struct {
		caps []string
		want string
	}{
		{[]string{"body", "body-markup"}, `Can't say "a &lt; b" &amp; &lt;b&gt;leave&lt;/b&gt;`},
		{[]string{"body"}, text},
	}
	for _, tt := range tests {
		server := &fakeServer{caps: tt.caps}
		n := &Notifier{notifier: server}
		if err := n.ShowError(text); err != nil {
			t.Fatal(err)
		}
		if server.body != tt.want {
			t.Errorf("caps %v: body %q, want %q", tt.caps, server.body, tt.want)
		}
	}
}

// 0 ms means "never goes away" to a notification server.
func TestNotificationsGoAway(t *testing.T) {
	server := &fakeServer{}
	n := &Notifier{notifier: server}
	if err := n.ShowTranscription("hello"); err != nil || server.ms != 3000 {
		t.Errorf("transcription: %d ms, %v, want 3000", server.ms, err)
	}
	if err := n.ShowError("oops"); err != nil || server.ms != 10000 {
		t.Errorf("error: %d ms, %v, want 10000", server.ms, err)
	}
}
