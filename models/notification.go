package models

import "time"

const (
	NotificationQueued     = "queued"
	NotificationProcessing = "processing"
	NotificationRetrying   = "retrying"
	NotificationSent       = "sent"
	NotificationFailed     = "failed"
)

type Notification struct {
	ID             string     `json:"id"`
	Status         string     `json:"status"`
	AttemptCount   int        `json:"attempt_count"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	ClaimUntil     *time.Time `json:"-"`
	FailureReason  *string    `json:"-"`
	SentAt         *time.Time `json:"sent_at"`
	IdempotencyKey string     `json:"-"`
	Fingerprint    string     `json:"-"`
	Recipient      string     `json:"-"`
	Subject        string     `json:"-"`
	Body           string     `json:"-"`
}
