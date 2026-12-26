package main

import (
	"log/slog"
	"time"

	"github.com/lib/pq"
)

// startNotifyListener opens a dedicated connection for PostgreSQL LISTEN and
// forwards notifications to notifyCh. It returns a close function that stops
// the listener and waits for the goroutine to exit.
//
// When dsn is empty or channel is empty, it returns a no-op close function and
// notifyCh remains nil — the dispatch loop's nil-channel select case safely
// blocks forever.
//
// onNotify, when non-nil, is called for EVERY notification, before the dispatch wake-up is queued and whether or not one is already pending. The dispatch channel coalesces (a pending
// wake-up swallows the next), which is right for a dispatcher and wrong for a hold: a held run is `running`, so a NOTIFY finds nothing to dispatch, and the worker uses this to nudge its
// held store-driven waits (a signal or a promise) to recheck the store at once (cleat#4162, ResidentSet.Nudge). It must not block: it runs on the listener's goroutine.
func startNotifyListener(dsn, channel string, notifyCh chan<- struct{}, onNotify func(), logger *slog.Logger) func() {
	if dsn == "" || channel == "" {
		return func() {}
	}

	report := func(ev pq.ListenerEventType, err error) {
		if err != nil {
			logger.Warn("pg notify listener event", "event", ev, "error", err)
		}
	}
	listener := pq.NewListener(dsn, 10*time.Second, 30*time.Second, report)
	if err := listener.Listen(channel); err != nil {
		logger.Warn("pg notify listen failed, dispatch will rely on polling", "channel", channel, "error", err)
		listener.Close()
		return func() {}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		// The NOTIFY listener loop. A panic here -- a malformed payload, a nil
		// deref -- killed the worker process. cleat#1769.
		defer recoverBackgroundGoroutine(logger, "", "pg-notify-listener")
		forwardNotifications(listener.Notify, notifyCh, onNotify)
	}()

	return func() {
		listener.Close()
		<-done
	}
}

// forwardNotifications drains notifications until the channel is closed.
//
// A nil notification is not the end. lib/pq sends one on Listener.Notify after EVERY reconnect, to say that notifications may have been lost while the connection was down (lib/pq doc.go,
// "Notifications"; notify.go sends it right after ListenerEventReconnected). This loop used to return on it, so the first dropped listener connection ended the forwarding for the life of the
// process: no dispatch wake-up and no held-run nudge after that, and pq's own loop would block once the Notify buffer filled (cleat#4690). The listener is the one thing that can tell the
// worker it may have missed a wake-up, so a nil is treated as exactly that: one nudge and one dispatch wake-up, the same as a real notification.
func forwardNotifications(in <-chan *pq.Notification, notifyCh chan<- struct{}, onNotify func()) {
	for range in {
		if onNotify != nil {
			onNotify()
		}
		select {
		case notifyCh <- struct{}{}:
		default:
			// Already pending: don't block.
		}
	}
}
