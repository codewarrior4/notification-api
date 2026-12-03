package notifications

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/mail"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
)

type submission struct {
	To      string `json:"to"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

func (s *submission) Rules() validation.Rules {
	return validation.For(s,
		rule.Field(&s.To, rule.Required, rule.Max(254)),
		rule.Field(&s.Subject, rule.Required, rule.Max(255)),
		rule.Field(&s.Body, rule.Required, rule.Max(10000)),
	)
}

type acceptance struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

func Store(r *web.Request) *web.Response {
	fields, err := r.JSON[json.RawMessage]()
	if err != nil {
		return web.Fail(err)
	}
	var input submission
	if err := json.Unmarshal(fields, &input); err != nil {
		return problem(http.StatusUnprocessableEntity, "Provide to, subject, and body as strings.")
	}
	violations, err := validation.Validate(r, &input)
	if err != nil {
		return web.Fail(err)
	}
	if len(violations) != 0 {
		return web.Fail(&web.InputError{Fields: violations})
	}
	address, err := mail.ParseAddress(input.To)
	if err != nil || address.Address != input.To || address.Name != "" || strings.ContainsAny(input.To, "\x00\r\n") {
		return problem(http.StatusUnprocessableEntity, "The to field must be a single email address.")
	}
	if strings.TrimSpace(input.Subject) == "" || strings.ContainsAny(input.Subject, "\x00\r\n") {
		return problem(http.StatusUnprocessableEntity, "The subject must contain text on a single line.")
	}
	if strings.TrimSpace(input.Body) == "" || strings.ContainsRune(input.Body, 0) {
		return problem(http.StatusUnprocessableEntity, "The body must contain text.")
	}
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 || strings.TrimSpace(keys[0]) == "" || !utf8.ValidString(keys[0]) || utf8.RuneCountInString(keys[0]) > 128 {
		return problem(http.StatusUnprocessableEntity, "Provide one Idempotency-Key of at most 128 characters.")
	}

	payload, err := json.Marshal(input)
	if err != nil {
		return web.Fail(err)
	}
	digest := sha256.Sum256(payload)
	fingerprint := hex.EncodeToString(digest[:])
	notification, err := store(r, keys[0], fingerprint, input)
	if err != nil {
		return web.Fail(err)
	}
	if notification.Fingerprint != fingerprint {
		return problem(http.StatusConflict, "This idempotency key was already used with a different request.")
	}

	return web.JSON(acceptance{ID: notification.ID, Status: notification.Status}).
		WithStatus(http.StatusAccepted).
		WithHeader("Location", "/api/notifications/"+notification.ID)
}

func store(ctx context.Context, key, fingerprint string, input submission) (models.Notification, error) {
	return db.TransactionValue(ctx, func(ctx context.Context) (models.Notification, error) {
		notification, created, err := model.FirstOrCreate[models.Notification](ctx,
			db.Values{"idempotency_key": key},
			db.Values{
				"id":          uuid.NewString(),
				"fingerprint": fingerprint,
				"recipient":   input.To,
				"subject":     input.Subject,
				"body":        input.Body,
				"status":      models.NotificationQueued,
			},
		)
		if err != nil || !created {
			return notification, err
		}

		err = model.Create(ctx, &models.NotificationOutbox{ID: notification.ID})
		return notification, err
	})
}

func Show(r *web.Request) *web.Response {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return problem(http.StatusNotFound, "Notification not found.")
	}
	notification, err := model.Query[models.Notification]().On(db.Writer(r)).Find(r, id.String())
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(notification)
}

func problem(status int, message string) *web.Response {
	return web.JSON(map[string]string{"message": message}).WithStatus(status)
}
