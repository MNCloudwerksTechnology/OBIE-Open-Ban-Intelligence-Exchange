package daemon

import (
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"time"
)

// States the node reports to the service manager (sd_notify(3)).
const (
	// notifyReady: every subsystem has started. It ends systemctl start.
	notifyReady = "READY=1"
	// notifyStopping: the node shuts down on purpose.
	notifyStopping = "STOPPING=1"
)

// notifyTimeout bounds handing a state to the service manager.
const notifyTimeout = 5 * time.Second

// notify reports state to the service manager that started the process, as a
// unit with Type=notify needs; without one (NOTIFY_SOCKET) it does nothing.
func notify(state string) error {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return nil
	}
	if !strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "@") { // e.g. vsock, which no unit of a server uses
		return fmt.Errorf("NOTIFY_SOCKET %q is no Unix socket", path)
	}
	// net takes @ for the abstract namespace, as systemd does.
	conn, err := net.DialTimeout("unixgram", path, notifyTimeout) // #nosec G704 -- the socket the service manager named.
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetWriteDeadline(time.Now().Add(notifyTimeout)); err != nil {
		return err
	}
	_, err = conn.Write([]byte(state))
	return err
}

// tellServiceManager is notify with a failure logged: the node works on.
func tellServiceManager(state string, log *slog.Logger) {
	if err := notify(state); err != nil {
		log.Warn("cannot tell the service manager the state of the node", "state", state, "error", err,
			"next", "see how systemd started the node: systemctl status obied; the shipped unit has Type=notify")
	}
}
