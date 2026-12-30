package typing

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	portalName    = "org.freedesktop.portal.Desktop"
	portalPath    = "/org/freedesktop/portal/desktop"
	remoteDesktop = "org.freedesktop.portal.RemoteDesktop."

	keyboard        = uint32(1) // device type
	untilRevoked    = uint32(2) // persist_mode
	portalTimeout   = 10 * time.Second
	dialogTimeout   = 2 * time.Minute
	betweenKeys     = 2 * time.Millisecond
	focusAfterStart = 300 * time.Millisecond
)

var errRefused = errors.New("typing was not allowed")

// typeWithPortal types through the RemoteDesktop portal. The first time, the
// desktop asks the user; after that the saved token answers for them.
func (t *Typer) typeWithPortal(text string) error {
	if t.refused {
		return errRefused
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return err
	}
	defer conn.Close() // also ends the portal session

	p := &portal{conn: conn, signals: make(chan *dbus.Signal, 16)}
	conn.Signal(p.signals)
	if err := conn.AddMatchSignal(
		dbus.WithMatchInterface("org.freedesktop.portal.Request"),
		dbus.WithMatchMember("Response"),
	); err != nil {
		return err
	}

	results, err := p.request("CreateSession", portalTimeout,
		map[string]dbus.Variant{"session_handle_token": dbus.MakeVariant("voxt")})
	if err != nil {
		return err
	}
	handle, _ := results["session_handle"].Value().(string)
	session := dbus.ObjectPath(handle)
	if !session.IsValid() {
		return errors.New("the desktop portal gave no session")
	}

	options := map[string]dbus.Variant{
		"types":        dbus.MakeVariant(keyboard),
		"persist_mode": dbus.MakeVariant(untilRevoked),
	}
	if token, err := os.ReadFile(t.tokenPath); err == nil && len(token) > 0 {
		options["restore_token"] = dbus.MakeVariant(string(token))
	}
	if _, err := p.request("SelectDevices", portalTimeout, options, session); err != nil {
		return err
	}

	results, err = p.request("Start", dialogTimeout, map[string]dbus.Variant{}, session, "")
	if errors.Is(err, errRefused) {
		t.refused = true
	}
	if err != nil {
		return err
	}
	// Each token works once and comes with the next one.
	if token, ok := results["restore_token"].Value().(string); ok {
		if err := os.WriteFile(t.tokenPath, []byte(token), 0600); err != nil {
			log.Printf("Could not keep the typing permission: %v", err)
		}
	}

	// The dialog had the focus; let the window get it back.
	time.Sleep(focusAfterStart)
	desktop := conn.Object(portalName, portalPath)
	for _, r := range text {
		for _, state := range []uint32{1, 0} { // press, release
			call := desktop.Call(remoteDesktop+"NotifyKeyboardKeysym", 0,
				session, map[string]dbus.Variant{}, keysym(r), state)
			if call.Err != nil {
				return fmt.Errorf("typing stopped: %w", call.Err)
			}
		}
		time.Sleep(betweenKeys)
	}
	return nil
}

// keysym is the X11 key symbol for a character: Latin-1 as it is, the rest
// in the Unicode range.
func keysym(r rune) int32 {
	if r <= 0xff {
		return r
	}
	return 0x01000000 + r
}

// portal makes calls that answer later, with a signal.
type portal struct {
	conn    *dbus.Conn
	signals chan *dbus.Signal
	calls   int
}

// request calls a RemoteDesktop method and waits for its Response signal.
// args go before the options.
func (p *portal) request(method string, timeout time.Duration, options map[string]dbus.Variant, args ...any) (map[string]dbus.Variant, error) {
	p.calls++
	token := fmt.Sprintf("voxt%d", p.calls)
	options["handle_token"] = dbus.MakeVariant(token)
	// The path is known before the call, so an early answer isn't missed.
	sender := strings.ReplaceAll(strings.TrimPrefix(p.conn.Names()[0], ":"), ".", "_")
	path := dbus.ObjectPath(portalPath + "/request/" + sender + "/" + token)

	call := p.conn.Object(portalName, portalPath).Call(remoteDesktop+method, 0, append(args, options)...)
	if call.Err != nil {
		return nil, fmt.Errorf("the desktop can't type for voxt: %w", call.Err)
	}

	deadline := time.After(timeout)
	for {
		select {
		case <-deadline:
			return nil, errors.New("the desktop portal didn't answer")
		case signal, ok := <-p.signals:
			if !ok {
				return nil, errors.New("the session bus went away")
			}
			if signal.Path != path || len(signal.Body) < 2 {
				continue
			}
			if code, _ := signal.Body[0].(uint32); code != 0 {
				return nil, errRefused
			}
			results, _ := signal.Body[1].(map[string]dbus.Variant)
			return results, nil
		}
	}
}
