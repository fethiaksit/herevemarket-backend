package models

import (
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

type IdempotencyRecord struct {
	ID             primitive.ObjectID     `bson:"_id,omitempty" json:"id"`
	Key            string                 `bson:"key" json:"key"`
	Scope          string                 `bson:"scope" json:"scope"`
	UserID         *primitive.ObjectID    `bson:"userId,omitempty" json:"userId,omitempty"`
	RequestHash    string                 `bson:"requestHash" json:"requestHash"`
	Status         string                 `bson:"status" json:"status"`
	OrderID        *primitive.ObjectID    `bson:"orderId,omitempty" json:"orderId,omitempty"`
	ResponseStatus int                    `bson:"responseStatus" json:"responseStatus"`
	ResponseBody   map[string]interface{} `bson:"responseBody,omitempty" json:"responseBody,omitempty"`
	LockedUntil    time.Time              `bson:"lockedUntil" json:"lockedUntil"`
	CreatedAt      time.Time              `bson:"createdAt" json:"createdAt"`
	UpdatedAt      time.Time              `bson:"updatedAt" json:"updatedAt"`
	ExpiresAt      time.Time              `bson:"expiresAt" json:"expiresAt"`
}
