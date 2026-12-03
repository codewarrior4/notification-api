package feature_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/mail"
	"go.laravel.com/mailtest"
	"go.laravel.com/model"
	"go.laravel.com/queuetest"

	"app/jobs"
	"app/models"
	"app/tests"
)

const notificationsPath = "/api/notifications"

type acceptedNotification struct {
	ID string `json:"id"`
}

func notificationPayload() map[string]string {
	return map[string]string{
		"to": "recipient@example.com", "subject": "Order confirmed", "body": "We received your order.",
	}
}

func TestNotificationSubmissionAndDelivery(t *testing.T) {
	client := tests.New(t, laraveltest.Queue("database"))
	emails := mailtest.New(client)
	queued := queuetest.New(client)
	submitter := client.WithHeader("Idempotency-Key", "order-123")
	payload := notificationPayload()
	first := submitter.PostJSON(notificationsPath, payload).AssertStatus(http.StatusAccepted)
	id := first.JSON[acceptedNotification]().ID
	path := notificationsPath + "/" + id
	first.AssertHeader("Location", path).AssertJSONPath("status", "queued")
	submitter.PostJSON(notificationsPath, payload).AssertStatus(http.StatusAccepted).
		AssertExactJSON(map[string]string{"id": id, "status": "queued"})
	payload["body"] = "This is a different notification."
	submitter.PostJSON(notificationsPath, payload).AssertStatus(http.StatusConflict)

	client.AssertDatabaseCount("notifications", 1).AssertDatabaseCount("notification_outbox", 1)
	emails.AssertNothingSent()
	dispatchNotifications(t, client)
	dispatchNotifications(t, client)
	client.AssertDatabaseEmpty("notification_outbox")
	queued.AssertPushedTimes[jobs.SendNotification](1)
	queued.AssertPushed(func(job queuetest.Job[jobs.SendNotification]) bool {
		return job.Job.NotificationID == id && job.Connection == "database" && job.Queue == "notifications"
	})
	job := jobs.SendNotification{NotificationID: id}
	client.Attempt(job).AssertSucceeded()

	client.Get(path).AssertOK().
		AssertExactJSONStructure([]string{"id", "status", "attempt_count", "created_at", "updated_at", "sent_at"}).
		AssertJSONPath("id", id).AssertJSONPath("status", "sent").AssertJSONPath("attempt_count", 1)
	submitter.PostJSON(notificationsPath, notificationPayload()).AssertStatus(http.StatusAccepted).
		AssertJSONPath("id", id).AssertJSONPath("status", "sent")

	// An outbox replay must not resend a completed notification.
	client.Attempt(job).AssertSucceeded()
	sent := emails.Emails()
	if len(sent) != 1 || sent[0].ID != id || sent[0].To[0].Email != payload["to"] ||
		sent[0].Subject != payload["subject"] || sent[0].Text != notificationPayload()["body"] {
		t.Fatalf("unexpected email delivery: %+v", sent)
	}
}

func TestNotificationRequestErrors(t *testing.T) {
	client := tests.New(t)
	submitter := client.WithHeader("Idempotency-Key", "validation-check")
	client.PostJSON(notificationsPath, notificationPayload()).AssertStatus(http.StatusUnprocessableEntity)
	submitter.PostBody(notificationsPath, "application/json", []byte(`{"to":`)).AssertStatus(http.StatusBadRequest)
	submitter.PostJSON(notificationsPath, map[string]any{"to": 42}).AssertStatus(http.StatusUnprocessableEntity)
	submitter.PostJSON(notificationsPath, map[string]string{}).AssertStatus(http.StatusUnprocessableEntity)
	payload := notificationPayload()
	payload["to"] = "Recipient <recipient@example.com>"
	submitter.PostJSON(notificationsPath, payload).AssertStatus(http.StatusUnprocessableEntity)
	client.Get(notificationsPath + "/550e8400-e29b-41d4-a716-446655440000").AssertNotFound()
	client.AssertDatabaseEmpty("notifications").AssertDatabaseEmpty("notification_outbox")
}

func TestNotificationDeliveryFailures(t *testing.T) {
	t.Run("permanent rejection", func(t *testing.T) {
		path, client, job, attempts := setupFailingNotification(t, http.StatusUnprocessableEntity)
		client.Attempt(job).AssertSucceeded()
		client.Get(path).AssertOK().AssertJSONPath("status", "failed").AssertJSONPath("attempt_count", 1)
		if *attempts != 1 {
			t.Fatalf("delivery attempts = %d, want 1", *attempts)
		}
	})
	t.Run("temporary rejection", func(t *testing.T) {
		path, client, job, attempts := setupFailingNotification(t, http.StatusServiceUnavailable)
		client.Attempt(job).AssertReleasedAfter(time.Minute)
		client.Get(path).AssertOK().AssertJSONPath("status", "retrying").AssertJSONPath("attempt_count", 1)
		client.Travel(time.Minute)
		client.Attempt(job).AssertReleasedAfter(5 * time.Minute)
		client.Get(path).AssertOK().AssertJSONPath("status", "retrying").AssertJSONPath("attempt_count", 2)
		client.Travel(5 * time.Minute)
		client.Attempt(job).AssertSucceeded()
		client.Get(path).AssertOK().AssertJSONPath("status", "failed").AssertJSONPath("attempt_count", 3)
		if *attempts != 3 {
			t.Fatalf("delivery attempts = %d, want 3", *attempts)
		}
	})
}

func TestNotificationRecoversExpiredWorkerClaim(t *testing.T) {
	client := tests.New(t)
	emails := mailtest.New(client)
	id := client.WithHeader("Idempotency-Key", "recover-claim").
		PostJSON(notificationsPath, notificationPayload()).AssertStatus(http.StatusAccepted).
		JSON[acceptedNotification]().ID
	ctx := client.Context()
	client.TravelTo(date.Now(ctx).Truncate(time.Second))
	_, err := model.Query[models.Notification]().WhereEq("id", id).Update(ctx, db.Values{
		"status": models.NotificationProcessing, "attempt_count": 1, "claim_until": date.Now(ctx).Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	job := jobs.SendNotification{NotificationID: id}
	client.Attempt(job).AssertReleasedAfter(time.Minute)
	emails.AssertNothingSent()
	client.Travel(time.Minute)
	client.Attempt(job).AssertSucceeded()
	client.Get(notificationsPath+"/"+id).AssertOK().
		AssertJSONPath("status", "sent").AssertJSONPath("attempt_count", 2)
	if len(emails.Emails()) != 1 {
		t.Fatal("expected one email after recovering the expired claim")
	}
}

type failingTransport struct {
	status   int
	attempts int
}

func (f *failingTransport) Send(context.Context, *mail.Email) error {
	f.attempts++
	return &mail.RejectedError{Provider: "fake", Status: f.status, Err: errors.New("provider-private error")}
}

func setupFailingNotification(t *testing.T, status int) (string, *laraveltest.Client, jobs.SendNotification, *int) {
	t.Helper()
	transport := &failingTransport{status: status}
	client := tests.New(t, laraveltest.Env(map[string]string{"MAIL_MAILER": "fake"}),
		laraveltest.OptionFunc(func(_ testing.TB, options *laravel.Options) {
			options.Mailers = map[string]mail.Transport{"fake": transport}
		}))
	accepted := client.WithHeader("Idempotency-Key", "delivery-failure").
		PostJSON(notificationsPath, notificationPayload()).AssertStatus(http.StatusAccepted).
		JSON[acceptedNotification]()
	return notificationsPath + "/" + accepted.ID, client, jobs.SendNotification{NotificationID: accepted.ID}, &transport.attempts
}

func dispatchNotifications(t *testing.T, client *laraveltest.Client) {
	t.Helper()
	if err := jobs.DispatchNotifications(client.Context()); err != nil {
		t.Fatal(err)
	}
}
