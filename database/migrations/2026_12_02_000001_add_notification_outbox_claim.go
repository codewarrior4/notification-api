package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func addNotificationOutboxClaim(ctx context.Context) error {
	return schema.Alter(ctx, "notification_outbox", func(table *schema.Blueprint) {
		table.Timestamp("claim_until").Nullable()
	})
}
