package database

import (
	"context"
	"log"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func EnsureProductIndexes(db *mongo.Database) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	indexes := db.Collection("products").Indexes()

	for _, indexName := range []string{"barcode_unique"} {
		_, _ = indexes.DropOne(ctx, indexName)
	}

	barcodeIndex := mongo.IndexModel{
		Keys: bson.D{{Key: "barcode", Value: 1}},
		Options: options.Index().
			SetName("barcode_index").
			SetPartialFilterExpression(bson.M{
				"barcode": bson.M{
					"$exists": true,
				},
			}),
	}

	searchTextIndex := mongo.IndexModel{
		Keys: bson.D{
			{Key: "name", Value: "text"},
			{Key: "brand", Value: "text"},
			{Key: "description", Value: "text"},
		},
		Options: options.Index().SetName("product_search_text"),
	}

	if _, err := indexes.CreateOne(ctx, barcodeIndex); err != nil {
		log.Println("EnsureProductIndexes: barcode index warning:", err)
		return err
	}

	if _, err := indexes.CreateOne(ctx, searchTextIndex); err != nil {
		log.Println("EnsureProductIndexes: search text index warning:", err)
		return err
	}
	return nil
}

func EnsureUserIndexes(db *mongo.Database) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	emailIndex := mongo.IndexModel{
		Keys: bson.D{{Key: "email", Value: 1}},
		Options: options.Index().
			SetName("email_unique").
			SetUnique(true),
	}

	if _, err := db.Collection("users").Indexes().CreateOne(ctx, emailIndex); err != nil {
		log.Println("EnsureUserIndexes: users email index warning:", err)
		return err
	}

	if _, err := db.Collection("customers").Indexes().CreateOne(ctx, emailIndex); err != nil {
		log.Println("EnsureUserIndexes: customers email index warning:", err)
	}

	return nil
}

func EnsureOrderIndexes(db *mongo.Database) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	indexes := db.Collection("orders").Indexes()

	models := []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "userId", Value: 1}},
			Options: options.Index().SetName("userId_index"),
		},
		{
			Keys:    bson.D{{Key: "status", Value: 1}, {Key: "createdAt", Value: -1}},
			Options: options.Index().SetName("status_createdAt_index"),
		},
		{
			Keys:    bson.D{{Key: "createdAt", Value: -1}},
			Options: options.Index().SetName("createdAt_desc_index"),
		},
		{
			Keys: bson.D{{Key: "idempotencyScope", Value: 1}, {Key: "idempotencyKey", Value: 1}},
			Options: options.Index().
				SetName("order_idempotency_unique").
				SetUnique(true).
				SetPartialFilterExpression(bson.M{
					"idempotencyKey":   bson.M{"$type": "string"},
					"idempotencyScope": bson.M{"$type": "string"},
				}),
		},
	}

	for _, m := range models {
		if _, err := indexes.CreateOne(ctx, m); err != nil {
			log.Println("EnsureOrderIndexes warning:", err)
			return err
		}
	}
	return nil
}

func EnsureRefreshTokenIndexes(db *mongo.Database) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	indexes := db.Collection("refresh_tokens").Indexes()

	models := []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "tokenHash", Value: 1}},
			Options: options.Index().SetName("tokenHash_unique").SetUnique(true),
		},
		{
			Keys:    bson.D{{Key: "userId", Value: 1}},
			Options: options.Index().SetName("userId_index"),
		},
		{
			Keys:    bson.D{{Key: "familyId", Value: 1}},
			Options: options.Index().SetName("familyId_index"),
		},
		{
			Keys:    bson.D{{Key: "expiresAt", Value: 1}},
			Options: options.Index().SetName("expiresAt_ttl").SetExpireAfterSeconds(0),
		},
	}

	for _, m := range models {
		if _, err := indexes.CreateOne(ctx, m); err != nil {
			log.Println("EnsureRefreshTokenIndexes warning:", err)
			return err
		}
	}
	return nil
}

func EnsureIdempotencyIndexes(db *mongo.Database) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	indexes := db.Collection("idempotency_keys").Indexes()

	models := []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "key", Value: 1}, {Key: "scope", Value: 1}},
			Options: options.Index().SetName("key_scope_unique").SetUnique(true),
		},
		{
			Keys:    bson.D{{Key: "expiresAt", Value: 1}},
			Options: options.Index().SetName("idempotency_expiresAt_ttl").SetExpireAfterSeconds(0),
		},
	}

	for _, m := range models {
		if _, err := indexes.CreateOne(ctx, m); err != nil {
			log.Println("EnsureIdempotencyIndexes warning:", err)
			return err
		}
	}
	return nil
}
