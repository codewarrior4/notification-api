package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func createNotifications(ctx context.Context) error {
	if err := schema.Create(ctx, "notifications", func(table *schema.Blueprint) {
		table.UUID("id").Primary()
		table.String("idempotency_key").Length(128).Unique()
		table.String("fingerprint").Length(64)
		table.String("recipient").Length(254)
		table.String("subject")
		table.Text("body")
		table.String("status")
		table.Integer("attempt_count").Default(0)
		table.Timestamp("created_at")
		table.Timestamp("updated_at")
		table.Timestamp("sent_at").Nullable()
		table.Timestamp("claim_until").Nullable()
		table.String("failure_reason").Nullable()
	}); err != nil {
		return err
	}

	return schema.Create(ctx, "notification_outbox", func(table *schema.Blueprint) {
		table.UUID("notification_id").Primary()
		table.Timestamp("created_at")
		table.Foreign("notification_id").References("notifications", "id").CascadeOnDelete()
		table.Index("created_at", "notification_id")
	})
}
