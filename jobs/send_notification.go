package jobs

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/mail"
	"go.laravel.com/model"
	"go.laravel.com/queue"

	"app/models"
)

const maxDeliveryAttempts = 3

type SendNotification struct {
	NotificationID string
}

func (SendNotification) JobOptions() queue.Options {
	return queue.Options{
		Queue: "notifications", Timeout: 45 * time.Second,
		RetryFor: 24 * time.Hour, Backoff: []time.Duration{time.Minute, 5 * time.Minute},
	}
}

func (j SendNotification) Handle(ctx context.Context) error {
	now := date.Now(ctx)
	notification, err := j.claim(ctx, now)
	if errors.Is(err, sql.ErrNoRows) {
		return j.unclaimed(ctx, now)
	}
	if err != nil {
		return err
	}

	status, reason, delay := deliver(ctx, notification)

	// Persist the outcome even if the delivery context reached its deadline.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	now = date.Now(finish)
	var sentAt, nextAttempt *time.Time
	if status == models.NotificationSent {
		sentAt = &now
	}
	if delay > 0 {
		next := now.Add(delay)
		nextAttempt = &next
	}
	updated, err := model.Query[models.Notification]().
		WhereEq("id", notification.ID).
		WhereEq("status", models.NotificationProcessing).
		WhereEq("attempt_count", notification.AttemptCount).
		Update(finish, db.Values{
			"status": status, "updated_at": now, "sent_at": sentAt,
			"claim_until": nextAttempt, "failure_reason": reason,
		})
	if err != nil {
		return err
	}
	if updated != 0 && delay > 0 {
		return queue.Release(delay)
	}
	return nil
}

func (j SendNotification) claim(ctx context.Context, now time.Time) (models.Notification, error) {
	return db.TransactionValue(ctx, func(ctx context.Context) (models.Notification, error) {
		notification, err := model.Query[models.Notification]().
			WhereEq("id", j.NotificationID).
			WhereIn("status", []string{models.NotificationQueued, models.NotificationRetrying, models.NotificationProcessing}).
			Where("attempt_count", "<", maxDeliveryAttempts).
			WhereGroup(func(query *model.Builder[models.Notification]) *model.Builder[models.Notification] {
				return query.WhereNull("claim_until").OrWhere("claim_until", "<=", now)
			}).
			LockForUpdate().
			First(ctx)
		if err != nil {
			return notification, err
		}
		err = model.Update(ctx, &notification, db.Values{
			"status": models.NotificationProcessing, "attempt_count": notification.AttemptCount + 1,
			"claim_until": now.Add(time.Minute), "updated_at": now,
		})
		return notification, err
	})
}

func (j SendNotification) unclaimed(ctx context.Context, now time.Time) error {
	_, err := model.Query[models.Notification]().
		WhereEq("id", j.NotificationID).
		WhereEq("status", models.NotificationProcessing).
		Where("attempt_count", ">=", maxDeliveryAttempts).
		Where("claim_until", "<=", now).
		Update(ctx, db.Values{
			"status": models.NotificationFailed, "updated_at": now,
			"claim_until": nil, "failure_reason": "attempts_exhausted",
		})
	if err != nil {
		return err
	}

	notification, err := model.Query[models.Notification]().On(db.Writer(ctx)).
		WhereEq("id", j.NotificationID).
		WhereIn("status", []string{models.NotificationRetrying, models.NotificationProcessing}).
		Where("claim_until", ">", now).
		First(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return queue.Release(notification.ClaimUntil.Sub(now))
}

func (j SendNotification) Failed(ctx context.Context, _ error) error {
	now := date.Now(ctx)
	_, err := model.Query[models.Notification]().
		WhereEq("id", j.NotificationID).
		WhereGroup(func(query *model.Builder[models.Notification]) *model.Builder[models.Notification] {
			return query.WhereIn("status", []string{models.NotificationQueued, models.NotificationRetrying}).
				OrWhereGroup(func(active *model.Builder[models.Notification]) *model.Builder[models.Notification] {
					return active.WhereEq("status", models.NotificationProcessing).Where("claim_until", "<=", now)
				})
		}).
		Update(ctx, db.Values{
			"status": models.NotificationFailed, "updated_at": now,
			"claim_until": nil, "failure_reason": "queue_retry_window_exhausted",
		})
	return err
}

func deliver(ctx context.Context, notification models.Notification) (status, reason string, retryAfter time.Duration) {
	message := mail.Message{
		To:      []mail.Address{{Email: notification.Recipient}},
		Subject: notification.Subject,
		Text:    notification.Body,
	}
	mailer := new(mail.Mailer)
	email, err := mailer.Render(ctx, message)
	if err != nil {
		return models.NotificationFailed, "message_render_failed", 0
	}

	// Resend uses Email.ID as its provider idempotency key.
	email.ID = notification.ID
	send, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = mailer.SendEmail(send, email)
	if err == nil {
		return models.NotificationSent, "", 0
	}
	if rejection, ok := errors.AsType[interface {
		error
		Permanent() bool
	}](err); ok && rejection.Permanent() {
		return models.NotificationFailed, "transport_rejected", 0
	}
	switch notification.AttemptCount {
	case 1:
		return models.NotificationRetrying, "transport_error", time.Minute
	case 2:
		return models.NotificationRetrying, "transport_error", 5 * time.Minute
	default:
		return models.NotificationFailed, "attempts_exhausted", 0
	}
}
