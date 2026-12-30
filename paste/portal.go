package paste

import (
	"context"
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
	focusAfterStart = 300 * time.Millisecond

	// X11 key symbols
	shiftKey  = int32(0xffe1)
	insertKey = int32(0xff63)
)

var (
	errRefused     = errors.New("pasting was not allowed. To be asked again, restart voxt")
	errNoAnswer    = errors.New("the desktop didn't answer")
	errAsksAgain   = errors.New("this desktop asks at every dictation, and 3 seconds later it is too late to paste. It needs GNOME 45 or Plasma 6, with the box to remember your answer ticked")
	errUnsupported = errors.New("this desktop doesn't let voxt paste. Sway needs wtype installed")
)

// pasteWithPortal presses the keys through the RemoteDesktop portal. The first
// time, the desktop asks the user; after that the saved token answers for them.
func (p *Paster) pasteWithPortal(start time.Time) error {
	if p.refused {
		return errRefused
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return err
	}
	defer conn.Close() // also ends the portal session

	desktop := &portal{conn: conn, signals: make(chan *dbus.Signal, 16)}
	conn.Signal(desktop.signals)
	if err := conn.AddMatchSignal(
		dbus.WithMatchInterface("org.freedesktop.portal.Request"),
		dbus.WithMatchMember("Response"),
	); err != nil {
		return err
	}

	results, err := desktop.request("CreateSession", portalTimeout,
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
	if token, err := os.ReadFile(p.permissionPath); err == nil && len(token) > 0 {
		options["restore_token"] = dbus.MakeVariant(string(token))
	}
	if _, err := desktop.request("SelectDevices", portalTimeout, options, session); err != nil {
		// A damaged token is refused; without one the desktop asks again.
		if errors.Is(err, errUnsupported) && options["restore_token"].Value() != nil && os.Remove(p.permissionPath) == nil {
			return p.pasteWithPortal(start)
		}
		return err
	}

	results, err = desktop.request("Start", dialogTimeout, map[string]dbus.Variant{}, session, "")
	if errors.Is(err, errRefused) {
		p.refused = true
	}
	if err != nil {
		return err
	}
	// Each token works once and comes with the next one.
	token, remembered := results["restore_token"].Value().(string)
	if remembered {
		if err := os.WriteFile(p.permissionPath, []byte(token), 0600); err != nil {
			log.Printf("Could not keep the permission to paste: %v", err)
		}
	}

	if time.Since(start) > MaxWait {
		if !remembered {
			return errAsksAgain
		}
		return ErrLate
	}
	// The dialog had the focus; let the window get it back.
	time.Sleep(focusAfterStart)
	ctx, cancel := context.WithTimeout(context.Background(), portalTimeout)
	defer cancel()
	object := conn.Object(portalName, portalPath)
	for _, key := range []struct {
		sym   int32
		state uint32
	}{{shiftKey, 1}, {insertKey, 1}, {insertKey, 0}, {shiftKey, 0}} {
		call := object.CallWithContext(ctx, remoteDesktop+"NotifyKeyboardKeysym", 0,
			session, map[string]dbus.Variant{}, key.sym, key.state)
		if call.Err != nil {
			return fmt.Errorf("pasting failed: %w", call.Err)
		}
	}
	return nil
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

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	call := p.conn.Object(portalName, portalPath).CallWithContext(ctx, remoteDesktop+method, 0, append(args, options)...)
	if call.Err != nil {
		log.Printf("Portal call %s failed: %v", method, call.Err)
		if ctx.Err() != nil {
			return nil, errNoAnswer
		}
		return nil, errUnsupported
	}

	for {
		select {
		case <-ctx.Done():
			return nil, errNoAnswer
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
