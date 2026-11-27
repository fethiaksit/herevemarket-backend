package models

import (
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

type RefreshToken struct {
	ID               primitive.ObjectID  `bson:"_id,omitempty" json:"id"`
	UserID           primitive.ObjectID  `bson:"userId" json:"userId"`
	TokenHash        string              `bson:"tokenHash" json:"tokenHash"`
	JTI              string              `bson:"jti,omitempty" json:"jti,omitempty"`
	FamilyID         string              `bson:"familyId,omitempty" json:"familyId,omitempty"`
	SourceCollection string              `bson:"sourceCollection,omitempty" json:"sourceCollection,omitempty"`
	ExpiresAt        time.Time           `bson:"expiresAt" json:"expiresAt"`
	Revoked          bool                `bson:"revoked" json:"revoked"`
	RevokedAt        *time.Time          `bson:"revokedAt,omitempty" json:"revokedAt,omitempty"`
	RevokeReason     string              `bson:"revokeReason,omitempty" json:"revokeReason,omitempty"`
	CreatedAt        time.Time           `bson:"createdAt" json:"createdAt"`
	ReplacedByToken  *primitive.ObjectID `bson:"replacedByToken,omitempty" json:"replacedByToken,omitempty"`
	ReplacedByHash   string              `bson:"replacedByHash,omitempty" json:"replacedByHash,omitempty"`
}
