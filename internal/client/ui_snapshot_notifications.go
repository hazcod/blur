package client

import (
	"context"

	"github.com/hazcod/blur/internal/reminders"
)

// uiSnapshotNotifications lets the snapshot run read the permission status and
// nothing else. The notification centre is the person's real one, while the
// run's store is empty, so reconciling would remove their reminders as stale.
func uiSnapshotNotifications(port reminders.NotificationPort) reminders.NotificationPort {
	return readOnlyNotifications{port}
}

type readOnlyNotifications struct{ port reminders.NotificationPort }

func (r readOnlyNotifications) Authorization(ctx context.Context) (reminders.Authorization, error) {
	return r.port.Authorization(ctx)
}

// RequestAuthorization never prompts; it reports the current status.
func (r readOnlyNotifications) RequestAuthorization(ctx context.Context) (reminders.Authorization, error) {
	return r.port.Authorization(ctx)
}

func (readOnlyNotifications) Snapshot(context.Context) (reminders.Snapshot, error) {
	return reminders.Snapshot{}, nil
}

func (readOnlyNotifications) Queue(context.Context, reminders.Notice) error {
	return reminders.ErrUnsupported
}

func (readOnlyNotifications) Remove(context.Context, []string) error { return nil }

func (readOnlyNotifications) RemoveAll(context.Context) error { return nil }
