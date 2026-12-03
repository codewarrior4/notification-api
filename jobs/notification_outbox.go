package jobs

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/queue"

	"app/models"
)

// DispatchNotifications drains a bounded batch so each scheduler tick can finish.
func DispatchNotifications(ctx context.Context) error {
	for range 100 {
		entry, err := claimOutboxEntry(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}

		// Remove the outbox record only after the queue confirms the write.
		// A crash between these operations may replay the same logical job.
		if _, err := queue.OnConnection("database").Dispatch(ctx, SendNotification{NotificationID: entry.ID}); err != nil {
			return err
		}
		_, err = model.Query[models.NotificationOutbox]().
			WhereEq("notification_id", entry.ID).
			WhereEq("claim_until", entry.ClaimUntil).
			Delete(ctx)
		if err != nil {
			return err
		}
	}
	return nil
}

func claimOutboxEntry(ctx context.Context) (models.NotificationOutbox, error) {
	return db.TransactionValue(ctx, func(ctx context.Context) (models.NotificationOutbox, error) {
		now := date.Now(ctx)
		entry, err := model.Query[models.NotificationOutbox]().
			WhereGroup(func(query *model.Builder[models.NotificationOutbox]) *model.Builder[models.NotificationOutbox] {
				return query.WhereNull("claim_until").OrWhere("claim_until", "<=", now)
			}).
			OrderBy("created_at").
			OrderBy("notification_id").
			LockForUpdate().
			SkipLocked().
			First(ctx)
		if err != nil {
			return entry, err
		}
		lease := now.Add(time.Minute).Truncate(time.Microsecond)
		err = model.Update(ctx, &entry, db.Values{"claim_until": lease})
		return entry, err
	})
}
