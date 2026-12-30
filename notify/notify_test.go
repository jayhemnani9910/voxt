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
}

func (f *fakeServer) GetCapabilities() ([]string, error) { return f.caps, nil }

func (f *fakeServer) SendNotification(n notify.Notification) (uint32, error) {
	f.body = n.Body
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
