package models

import "time"

type NotificationOutbox struct {
	ID         string     `db:"notification_id" json:"-"`
	CreatedAt  time.Time  `json:"-"`
	ClaimUntil *time.Time `json:"-"`
}

func (NotificationOutbox) TableName() string { return "notification_outbox" }
