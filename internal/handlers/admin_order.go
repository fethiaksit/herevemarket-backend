package handlers

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

func DeleteOrder(db *mongo.Database) gin.HandlerFunc {
	return func(c *gin.Context) {
		const route = "DELETE /admin/api/orders/:id"
		if err := ensureDBConnection(c.Request.Context(), db); err != nil {
			respondWithError(c, http.StatusServiceUnavailable, route, "database unavailable")
			return
		}

		orderID, err := primitive.ObjectIDFromHex(c.Param("id"))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
			return
		}

		ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
		defer cancel()

		// Atomically cancel and restore stock if the order was not yet cancelled/delivered
		_, restored, cancelErr := CancelOrderTransactional(ctx, db, orderID, nil)
		if cancelErr != nil {
			if errors.Is(cancelErr, mongo.ErrNoDocuments) {
				c.JSON(http.StatusNotFound, gin.H{"error": "order not found"})
				return
			}
			var deliveredErr errOrderDeliveredCannotCancel
			if errors.As(cancelErr, &deliveredErr) {
				respondOrderErrorWithCode(c, http.StatusConflict, "ORDER_ALREADY_DELIVERED", deliveredErr.Error())
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
			return
		}

		// If caller explicitly passed ?hardDelete=true, delete document after restocking; otherwise keep cancelled record or delete if requested by legacy UI
		if c.Query("keepRecord") == "true" {
			c.JSON(http.StatusOK, gin.H{"message": "order cancelled", "stockRestored": restored})
			return
		}

		result, err := db.Collection("orders").DeleteOne(ctx, bson.M{"_id": orderID})
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
			return
		}

		if result.DeletedCount == 0 {
			c.JSON(http.StatusNotFound, gin.H{"error": "order not found"})
			return
		}

		c.JSON(http.StatusOK, gin.H{"message": "order deleted", "stockRestored": restored})
	}
}
