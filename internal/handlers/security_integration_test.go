package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"golang.org/x/crypto/bcrypt"

	"backend/internal/config"
	"backend/internal/database"
	"backend/internal/handlers"
	"backend/internal/middleware"
	"backend/internal/models"
)

const (
	testMongoURI  = "mongodb://127.0.0.1:27017/herevemarket_test?replicaSet=rs0&directConnection=true"
	testDBName    = "herevemarket_test"
	testJWTSecret = "test-only-access-secret-minimum-32-bytes-long!"
)

func setupTestEnv(t *testing.T) (*mongo.Client, *mongo.Database, *gin.Engine) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	cfg, err := config.LoadFromMap(map[string]string{
		"APP_ENV":              "test",
		"MONGO_URI":            testMongoURI,
		"DB_NAME":              testDBName,
		"JWT_SECRET":           testJWTSecret,
		"REFRESH_TOKEN_SECRET": "test-only-refresh-secret-minimum-32-bytes-long!",
	})
	if err != nil {
		t.Fatalf("failed to load test config: %v", err)
	}
	config.AppEnv = cfg

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := mongo.Connect(ctx, options.Client().ApplyURI(testMongoURI))
	if err != nil {
		t.Fatalf("failed to connect to local test MongoDB replica set: %v", err)
	}

	if err := client.Ping(ctx, nil); err != nil {
		_ = client.Disconnect(ctx)
		t.Fatalf("failed to ping local test MongoDB replica set: %v", err)
	}

	db := client.Database(testDBName)
	if err := db.Drop(ctx); err != nil {
		_ = client.Disconnect(ctx)
		t.Fatalf("failed to drop test database: %v", err)
	}

	if err := database.EnsureProductIndexes(db); err != nil {
		t.Fatalf("EnsureProductIndexes failed: %v", err)
	}
	if err := database.EnsureUserIndexes(db); err != nil {
		t.Fatalf("EnsureUserIndexes failed: %v", err)
	}
	if err := database.EnsureOrderIndexes(db); err != nil {
		t.Fatalf("EnsureOrderIndexes failed: %v", err)
	}
	if err := database.EnsureRefreshTokenIndexes(db); err != nil {
		t.Fatalf("EnsureRefreshTokenIndexes failed: %v", err)
	}
	if err := database.EnsureIdempotencyIndexes(db); err != nil {
		t.Fatalf("EnsureIdempotencyIndexes failed: %v", err)
	}

	r := buildTestRouter(db, cfg)

	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_ = db.Drop(cleanCtx)
		_ = client.Disconnect(cleanCtx)
	})

	return client, db, r
}

func buildTestRouter(db *mongo.Database, env config.Config) *gin.Engine {
	r := gin.New()
	r.Use(gin.Recovery())

	r.POST("/auth/register", handlers.Register(db, env.JWTSecret, env.AccessTokenTTL))
	r.POST("/auth/login", handlers.Login(db, env.JWTSecret, env.AccessTokenTTL, env.RefreshTokenTTL))
	r.GET("/auth/me", middleware.UserAuth(env.JWTSecret), handlers.GetMe(db))
	r.PUT("/auth/me", middleware.UserAuth(env.JWTSecret), handlers.UpdateMe(db))
	r.POST("/auth/refresh", handlers.Refresh(db, env.JWTSecret, env.AccessTokenTTL, env.RefreshTokenTTL))
	r.POST("/auth/logout", handlers.Logout(db))
	r.POST("/admin/login", handlers.AdminLogin(db, env.JWTSecret, env.AccessTokenTTL, env.RefreshTokenTTL))

	r.GET("/products", handlers.GetProducts(db))
	r.GET("/products/campaign", handlers.GetCampaignProducts(db))
	r.GET("/products/campaigns", handlers.GetCampaignProducts(db))
	r.GET("/products/:id", handlers.GetPublicProductByID(db))
	r.GET("/categories", handlers.GetCategories(db))

	r.GET("/orders", middleware.UserAuth(env.JWTSecret), handlers.GetMyOrders(db))
	r.POST("/orders", handlers.CreateOrder(db, env.JWTSecret))
	r.POST("/public/orders", handlers.CreateOrder(db, env.JWTSecret))
	r.POST("/orders/guest", handlers.CreateOrder(db, env.JWTSecret))
	r.POST("/orders/:id/cancel", middleware.UserAuth(env.JWTSecret), handlers.CancelOrderHandler(db))

	user := r.Group("/user")
	user.Use(middleware.UserAuth(env.JWTSecret))
	{
		user.GET("/orders", handlers.GetMyOrders(db))
		user.POST("/orders/:id/cancel", handlers.CancelOrderHandler(db))
		user.GET("/addresses", handlers.GetUserAddresses(db))
		user.POST("/addresses", handlers.CreateUserAddress(db))
		user.PUT("/addresses/:id", handlers.UpdateUserAddress(db))
		user.DELETE("/addresses/:id", handlers.DeleteUserAddress(db))
		user.GET("/favorites", handlers.GetUserFavorites(db))
		user.POST("/favorites", handlers.AddUserFavorite(db))
		user.DELETE("/favorites/:productId", handlers.DeleteUserFavorite(db))
	}

	admin := r.Group("/admin/api")
	admin.Use(middleware.AdminAuth(env.JWTSecret))
	{
		admin.GET("/orders", handlers.AdminGetOrders(db))
		admin.GET("/orders/:id", handlers.AdminGetOrderByID(db))
		admin.PUT("/orders/:id/status", handlers.AdminUpdateOrderStatus(db))
		admin.POST("/orders/:id/cancel", handlers.CancelOrderHandler(db))
		admin.DELETE("/orders/:id", handlers.DeleteOrder(db))
	}

	return r
}

func performJSONRequest(r *gin.Engine, method, path string, body interface{}, headers map[string]string) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// 1. Eş zamanlı refresh token rotation & reuse detection
func TestConcurrentRefreshTokenRotationAndReuseDetection(t *testing.T) {
	_, _, r := setupTestEnv(t)

	regResp := performJSONRequest(r, http.MethodPost, "/auth/register", map[string]interface{}{
		"name":     "Rotation User",
		"email":    "rotation@example.com",
		"password": "StrongPassword123!",
	}, nil)
	if regResp.Code != http.StatusCreated {
		t.Fatalf("register failed: %d %s", regResp.Code, regResp.Body.String())
	}

	var regData map[string]interface{}
	_ = json.Unmarshal(regResp.Body.Bytes(), &regData)
	refreshToken, _ := regData["refreshToken"].(string)
	if refreshToken == "" {
		t.Fatal("expected refreshToken from register")
	}

	// Fire 2 concurrent refresh requests with the exact same refreshToken
	var wg sync.WaitGroup
	codes := make([]int, 2)
	bodies := make([]map[string]interface{}, 2)

	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			w := performJSONRequest(r, http.MethodPost, "/auth/refresh", map[string]interface{}{
				"refreshToken": refreshToken,
			}, nil)
			codes[idx] = w.Code
			var parsed map[string]interface{}
			_ = json.Unmarshal(w.Body.Bytes(), &parsed)
			bodies[idx] = parsed
		}(i)
	}
	wg.Wait()

	successCount := 0
	failCount := 0
	var newRefreshToken string
	for i, code := range codes {
		if code == http.StatusOK {
			successCount++
			newRefreshToken, _ = bodies[i]["refreshToken"].(string)
		} else if code == http.StatusUnauthorized {
			failCount++
		}
	}

	if successCount != 1 || failCount != 1 {
		t.Fatalf("expected exactly 1 success (200) and 1 failure (401) in concurrent refresh rotation, got codes=%v", codes)
	}

	// Because the second concurrent request triggered reuse detection on the already-consumed token,
	// the entire token family (including newRefreshToken) must now be revoked!
	reuseFollowup := performJSONRequest(r, http.MethodPost, "/auth/refresh", map[string]interface{}{
		"refreshToken": newRefreshToken,
	}, nil)
	if reuseFollowup.Code != http.StatusUnauthorized {
		t.Fatalf("expected token family to be revoked after reuse detection, got %d %s", reuseFollowup.Code, reuseFollowup.Body.String())
	}
}

// 2 & 3. Yetkisiz admin sipariş erişimi (401/403) ve kullanıcılar arası sipariş izolasyonu
func TestOrderAuthorizationAndCrossUserIsolation(t *testing.T) {
	_, db, r := setupTestEnv(t)

	// Seed a product
	prodID := primitive.NewObjectID()
	_, err := db.Collection("products").InsertOne(context.Background(), bson.M{
		"_id":         prodID,
		"name":        "Süt 1L",
		"price":       45.50,
		"saleEnabled": false,
		"salePrice":   0,
		"stock":       20,
		"isActive":    true,
		"isDeleted":   false,
	})
	if err != nil {
		t.Fatalf("seed product failed: %v", err)
	}

	// Register User A and User B
	regA := performJSONRequest(r, http.MethodPost, "/auth/register", map[string]interface{}{
		"name":     "User A",
		"email":    "usera@example.com",
		"password": "PasswordA123!",
	}, nil)
	var dataA map[string]interface{}
	_ = json.Unmarshal(regA.Body.Bytes(), &dataA)
	tokenA := dataA["accessToken"].(string)

	regB := performJSONRequest(r, http.MethodPost, "/auth/register", map[string]interface{}{
		"name":     "User B",
		"email":    "userb@example.com",
		"password": "PasswordB123!",
	}, nil)
	var dataB map[string]interface{}
	_ = json.Unmarshal(regB.Body.Bytes(), &dataB)
	tokenB := dataB["accessToken"].(string)

	// Unauthenticated GET /orders must return 401
	unauthOrders := performJSONRequest(r, http.MethodGet, "/orders", nil, nil)
	if unauthOrders.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated GET /orders, got %d", unauthOrders.Code)
	}

	// Unauthenticated GET /admin/api/orders must return 401
	unauthAdmin := performJSONRequest(r, http.MethodGet, "/admin/api/orders", nil, nil)
	if unauthAdmin.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated GET /admin/api/orders, got %d", unauthAdmin.Code)
	}

	// Normal customer calling GET /admin/api/orders must return 403 Forbidden
	forbiddenAdmin := performJSONRequest(r, http.MethodGet, "/admin/api/orders", nil, map[string]string{
		"Authorization": "Bearer " + tokenA,
	})
	if forbiddenAdmin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when customer calls GET /admin/api/orders, got %d", forbiddenAdmin.Code)
	}

	// User A creates an order
	orderRespA := performJSONRequest(r, http.MethodPost, "/orders", map[string]interface{}{
		"items": []map[string]interface{}{
			{"productId": prodID.Hex(), "quantity": 2},
		},
		"customer": map[string]interface{}{
			"title":  "Ev Adresi A",
			"detail": "Kadıköy Sokak No:1",
		},
		"paymentMethod": "cash",
	}, map[string]string{"Authorization": "Bearer " + tokenA})
	if orderRespA.Code != http.StatusCreated {
		t.Fatalf("User A order creation failed: %d %s", orderRespA.Code, orderRespA.Body.String())
	}

	// User B lists their orders via GET /user/orders and GET /orders -> must see 0 orders
	listB := performJSONRequest(r, http.MethodGet, "/user/orders", nil, map[string]string{
		"Authorization": "Bearer " + tokenB,
	})
	if listB.Code != http.StatusOK {
		t.Fatalf("User B GET /user/orders failed: %d", listB.Code)
	}
	var listBData struct {
		Data []models.Order `json:"data"`
	}
	_ = json.Unmarshal(listB.Body.Bytes(), &listBData)
	if len(listBData.Data) != 0 {
		t.Fatalf("User B should see 0 orders, got %d", len(listBData.Data))
	}

	// User A lists their orders -> must see 1 order
	listA := performJSONRequest(r, http.MethodGet, "/user/orders", nil, map[string]string{
		"Authorization": "Bearer " + tokenA,
	})
	var listAData struct {
		Data []models.Order `json:"data"`
	}
	_ = json.Unmarshal(listA.Body.Bytes(), &listAData)
	if len(listAData.Data) != 1 {
		t.Fatalf("User A should see 1 order, got %d", len(listAData.Data))
	}
}

// 4. Mevcut kullanıcı parola hash uyumluluğu (both users and customers collections) & 72-byte boundary
func TestLegacyBcryptCompatibilityAcrossUsersAndCustomers(t *testing.T) {
	_, db, r := setupTestEnv(t)

	legacyHash, _ := bcrypt.GenerateFromPassword([]byte("LegacyPass123"), 10)

	// Insert legacy user in `users` collection without role or isActive fields
	_, err := db.Collection("users").InsertOne(context.Background(), bson.M{
		"_id":          primitive.NewObjectID(),
		"email":        "legacy_user@example.com",
		"passwordHash": string(legacyHash),
		"name":         "Eski Kullanıcı",
		"phone":        "05551112233",
		"createdAt":    time.Now(),
	})
	if err != nil {
		t.Fatalf("insert legacy user failed: %v", err)
	}

	// Insert legacy customer in `customers` collection
	_, err = db.Collection("customers").InsertOne(context.Background(), bson.M{
		"_id":          primitive.NewObjectID(),
		"email":        "legacy_customer@example.com",
		"passwordHash": string(legacyHash),
		"firstName":    "Eski",
		"lastName":     "Müşteri",
		"phone":        "05554445566",
		"isActive":     true,
		"createdAt":    time.Now(),
	})
	if err != nil {
		t.Fatalf("insert legacy customer failed: %v", err)
	}

	for _, email := range []string{"legacy_user@example.com", "legacy_customer@example.com"} {
		loginResp := performJSONRequest(r, http.MethodPost, "/auth/login", map[string]interface{}{
			"email":    email,
			"password": "LegacyPass123",
		}, nil)
		if loginResp.Code != http.StatusOK {
			t.Fatalf("legacy login failed for %s: %d %s", email, loginResp.Code, loginResp.Body.String())
		}
		var loginData map[string]interface{}
		_ = json.Unmarshal(loginResp.Body.Bytes(), &loginData)
		token := loginData["accessToken"].(string)

		// Profile, addresses, and favorites must work for both legacy collections
		meResp := performJSONRequest(r, http.MethodGet, "/auth/me", nil, map[string]string{
			"Authorization": "Bearer " + token,
		})
		if meResp.Code != http.StatusOK {
			t.Fatalf("GET /auth/me failed for %s: %d %s", email, meResp.Code, meResp.Body.String())
		}

		addrResp := performJSONRequest(r, http.MethodPost, "/user/addresses", map[string]interface{}{
			"title":  "Ev",
			"detail": "Atatürk Cad. No:10",
		}, map[string]string{"Authorization": "Bearer " + token})
		if addrResp.Code != http.StatusCreated {
			t.Fatalf("POST /user/addresses failed for %s: %d %s", email, addrResp.Code, addrResp.Body.String())
		}
	}

	// Password > 72 bytes must be rejected on register with 400 PASSWORD_TOO_LONG
	longPass := "1234567890123456789012345678901234567890123456789012345678901234567890123" // 73 bytes
	tooLongResp := performJSONRequest(r, http.MethodPost, "/auth/register", map[string]interface{}{
		"name":     "Too Long",
		"email":    "toolong@example.com",
		"password": longPass,
	}, nil)
	if tooLongResp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >72 byte password, got %d", tooLongResp.Code)
	}
}

// 5, 6, 7 & 14. Üye siparişi, Misafir siparişi, Fiyat manipülasyonu engelleme & Kapıda kart/nakit ödeme doğrulaması
func TestMemberGuestOrderPriceIntegrityAndPaymentValidation(t *testing.T) {
	_, db, r := setupTestEnv(t)

	prodID := primitive.NewObjectID()
	_, err := db.Collection("products").InsertOne(context.Background(), bson.M{
		"_id":         prodID,
		"name":        "Zeytinyağı 2L",
		"price":       400.00,
		"saleEnabled": true,
		"salePrice":   349.90,
		"stock":       15,
		"isActive":    true,
		"isDeleted":   false,
	})
	if err != nil {
		t.Fatalf("seed product failed: %v", err)
	}

	// Client sends tampered price (0.01 TL) and door card payment object
	guestResp := performJSONRequest(r, http.MethodPost, "/public/orders", map[string]interface{}{
		"items": []map[string]interface{}{
			{
				"productId": prodID.Hex(),
				"name":      "Tampered Name",
				"price":     0.01,
				"quantity":  2,
			},
		},
		"totalPrice": 0.02,
		"customer": map[string]interface{}{
			"title":  "Misafir Müşteri",
			"detail": "Cumhuriyet Mah. 12. Sokak No:5",
			"phone":  "05320001122",
		},
		"paymentMethod": map[string]interface{}{
			"id":    "card",
			"label": "Kapıda Kredi Kartı (POS)",
		},
	}, nil)

	if guestResp.Code != http.StatusCreated {
		t.Fatalf("guest order creation failed: %d %s", guestResp.Code, guestResp.Body.String())
	}

	var orderData map[string]interface{}
	_ = json.Unmarshal(guestResp.Body.Bytes(), &orderData)

	// Server must calculate 2 * 349.90 = 699.80 (ignoring client's 0.01)
	totalPrice, _ := orderData["totalPrice"].(float64)
	if totalPrice != 699.80 {
		t.Fatalf("expected server-calculated totalPrice 699.80, got %v", totalPrice)
	}

	summary, _ := orderData["summary"].(map[string]interface{})
	if summary["subtotal"].(float64) != 800.00 || summary["discount"].(float64) != 100.20 || summary["total"].(float64) != 699.80 {
		t.Fatalf("unexpected order summary breakdown: %+v", summary)
	}

	// Reject raw card payload (cardNumber / cvv)
	rawCardResp := performJSONRequest(r, http.MethodPost, "/orders", map[string]interface{}{
		"items": []map[string]interface{}{
			{"productId": prodID.Hex(), "quantity": 1},
		},
		"customer": map[string]interface{}{
			"title":  "Test",
			"detail": "Test Adres",
		},
		"paymentMethod": "card",
		"cardNumber":    "4111111111111111",
		"cvv":           "123",
	}, nil)
	if rawCardResp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when raw card fields are sent, got %d %s", rawCardResp.Code, rawCardResp.Body.String())
	}

	// Reject invalid paymentMethod enum (even if label contains "kapı")
	badPaymentResp := performJSONRequest(r, http.MethodPost, "/orders", map[string]interface{}{
		"items": []map[string]interface{}{
			{"productId": prodID.Hex(), "quantity": 1},
		},
		"customer": map[string]interface{}{
			"title":  "Test",
			"detail": "Test Adres",
		},
		"paymentMethod": map[string]interface{}{
			"id":    "kapida_havale",
			"label": "Kapıda Ödeme",
		},
	}, nil)
	if badPaymentResp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported paymentMethod id, got %d", badPaymentResp.Code)
	}
}

// 8 & 9. Atomik stok düşümü & eş zamanlı son stok yarışı
func TestConcurrentLastStockItemRace(t *testing.T) {
	_, db, r := setupTestEnv(t)

	prodID := primitive.NewObjectID()
	_, err := db.Collection("products").InsertOne(context.Background(), bson.M{
		"_id":         prodID,
		"name":        "Son Ürün",
		"price":       100.0,
		"saleEnabled": false,
		"salePrice":   0,
		"stock":       1, // Only 1 item in stock!
		"isActive":    true,
		"isDeleted":   false,
	})
	if err != nil {
		t.Fatalf("seed product failed: %v", err)
	}

	const workers = 5
	var wg sync.WaitGroup
	codes := make([]int, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			w := performJSONRequest(r, http.MethodPost, "/orders", map[string]interface{}{
				"items": []map[string]interface{}{
					{"productId": prodID.Hex(), "quantity": 1},
				},
				"customer": map[string]interface{}{
					"title":  fmt.Sprintf("Müşteri %d", idx),
					"detail": "Adres Detay",
				},
				"paymentMethod": "cash",
			}, nil)
			codes[idx] = w.Code
		}(i)
	}
	wg.Wait()

	createdCount := 0
	for _, code := range codes {
		if code == http.StatusCreated {
			createdCount++
		}
	}

	if createdCount != 1 {
		t.Fatalf("expected exactly 1 order to succeed for stock=1 across %d concurrent requests, got %d (codes=%v)", workers, createdCount, codes)
	}

	var updatedProd models.Product
	_ = db.Collection("products").FindOne(context.Background(), bson.M{"_id": prodID}).Decode(&updatedProd)
	if updatedProd.Stock != 0 {
		t.Fatalf("expected final stock to be 0 (never negative), got %d", updatedProd.Stock)
	}
}

// 10 & 11. Idempotency tekrar oynatma, farklı payload ile 409 Conflict, ve yarım kalan (pending) kaydın crash recovery'si
func TestIdempotencyReplayConflictAndCrashRecovery(t *testing.T) {
	_, db, r := setupTestEnv(t)

	prodID := primitive.NewObjectID()
	_, _ = db.Collection("products").InsertOne(context.Background(), bson.M{
		"_id":         prodID,
		"name":        "Kahve 250g",
		"price":       150.0,
		"saleEnabled": false,
		"salePrice":   0,
		"stock":       10,
		"isActive":    true,
		"isDeleted":   false,
	})

	idemKey := "idem-test-key-001"
	payload := map[string]interface{}{
		"items": []map[string]interface{}{
			{"productId": prodID.Hex(), "quantity": 2},
		},
		"customer": map[string]interface{}{
			"title":  "Ev",
			"detail": "Moda Cad. No:3",
			"phone":  "05339998877",
		},
		"paymentMethod": "cash",
	}

	// First request creates order and decrements stock by 2 (10 -> 8)
	firstResp := performJSONRequest(r, http.MethodPost, "/orders", payload, map[string]string{
		"Idempotency-Key": idemKey,
	})
	if firstResp.Code != http.StatusCreated {
		t.Fatalf("first idempotent order failed: %d %s", firstResp.Code, firstResp.Body.String())
	}
	var firstData map[string]interface{}
	_ = json.Unmarshal(firstResp.Body.Bytes(), &firstData)
	firstOrderID := firstData["orderId"].(string)

	// Second request with same Idempotency-Key and identical payload replays the same order without deducting stock again
	secondResp := performJSONRequest(r, http.MethodPost, "/orders", payload, map[string]string{
		"Idempotency-Key": idemKey,
	})
	if secondResp.Code != http.StatusCreated {
		t.Fatalf("second idempotent replay failed: %d %s", secondResp.Code, secondResp.Body.String())
	}
	var secondData map[string]interface{}
	_ = json.Unmarshal(secondResp.Body.Bytes(), &secondData)
	if secondData["orderId"].(string) != firstOrderID {
		t.Fatalf("expected replayed orderId %s, got %s", firstOrderID, secondData["orderId"])
	}
	if secondData["idempotentReplay"] != true {
		t.Fatalf("expected idempotentReplay=true on replay")
	}

	// Verify stock was only decremented once (10 - 2 = 8)
	var prodAfterReplay models.Product
	_ = db.Collection("products").FindOne(context.Background(), bson.M{"_id": prodID}).Decode(&prodAfterReplay)
	if prodAfterReplay.Stock != 8 {
		t.Fatalf("expected stock=8 after idempotent replay, got %d", prodAfterReplay.Stock)
	}

	// Third request with SAME Idempotency-Key but DIFFERENT quantity must return 409 Conflict (IDEMPOTENCY_CONFLICT)
	differentPayload := map[string]interface{}{
		"items": []map[string]interface{}{
			{"productId": prodID.Hex(), "quantity": 5},
		},
		"customer": map[string]interface{}{
			"title":  "Ev",
			"detail": "Moda Cad. No:3",
			"phone":  "05339998877",
		},
		"paymentMethod": "cash",
	}
	conflictResp := performJSONRequest(r, http.MethodPost, "/orders", differentPayload, map[string]string{
		"Idempotency-Key": idemKey,
	})
	if conflictResp.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when reusing Idempotency-Key with different payload, got %d %s", conflictResp.Code, conflictResp.Body.String())
	}

	// Simulate a crashed process that left a stale `pending` idempotency record (lockedUntil in the past) before committing an order
	staleKey := "idem-stale-crash-key"
	staleOrderResp := performJSONRequest(r, http.MethodPost, "/orders", payload, map[string]string{
		"Idempotency-Key": staleKey,
	})
	if staleOrderResp.Code != http.StatusCreated {
		t.Fatalf("setup stale order failed: %d", staleOrderResp.Code)
	}
	var staleData map[string]interface{}
	_ = json.Unmarshal(staleOrderResp.Body.Bytes(), &staleData)
	staleOrderID, _ := primitive.ObjectIDFromHex(staleData["orderId"].(string))

	// Roll back the order and set the idempotency record back to stale pending to simulate a mid-request crash
	_, _ = db.Collection("orders").DeleteOne(context.Background(), bson.M{"_id": staleOrderID})
	_, _ = db.Collection("products").UpdateOne(context.Background(), bson.M{"_id": prodID}, bson.M{"$inc": bson.M{"stock": 2}})
	_, _ = db.Collection("idempotency_keys").UpdateOne(
		context.Background(),
		bson.M{"key": staleKey},
		bson.M{
			"$set": bson.M{
				"status":       "pending",
				"lockedUntil":  time.Now().Add(-1 * time.Minute),
				"responseBody": bson.M{},
			},
			"$unset": bson.M{"orderId": ""},
		},
	)

	// Retrying with the same key after lock expiration must recover and complete the order cleanly!
	recoveredResp := performJSONRequest(r, http.MethodPost, "/orders", payload, map[string]string{
		"Idempotency-Key": staleKey,
	})
	if recoveredResp.Code != http.StatusCreated {
		t.Fatalf("expected stale pending idempotency record to recover and return 201, got %d %s", recoveredResp.Code, recoveredResp.Body.String())
	}
}

// 12 & 13. Transaction rollback & Sipariş iptalinde tek seferlik stok iadesi ve delivered sipariş iptal engeli
func TestTransactionRollbackAndOrderCancellationRestock(t *testing.T) {
	_, db, r := setupTestEnv(t)

	prod1ID := primitive.NewObjectID()
	prod2ID := primitive.NewObjectID()
	_, _ = db.Collection("products").InsertMany(context.Background(), []interface{}{
		bson.M{
			"_id":         prod1ID,
			"name":        "Ürün 1",
			"price":       50.0,
			"saleEnabled": false,
			"salePrice":   0,
			"stock":       5,
			"isActive":    true,
			"isDeleted":   false,
		},
		bson.M{
			"_id":         prod2ID,
			"name":        "Ürün 2 (Stoksuz)",
			"price":       75.0,
			"saleEnabled": false,
			"salePrice":   0,
			"stock":       1, // Requesting 3 of prod2 will fail after prod1 stock was decremented in tx
			"isActive":    true,
			"isDeleted":   false,
		},
	})

	// Multi-item order where item 1 has stock (5 >= 2) but item 2 has insufficient stock (1 < 3)
	rollbackResp := performJSONRequest(r, http.MethodPost, "/orders", map[string]interface{}{
		"items": []map[string]interface{}{
			{"productId": prod1ID.Hex(), "quantity": 2},
			{"productId": prod2ID.Hex(), "quantity": 3},
		},
		"customer": map[string]interface{}{
			"title":  "Ev",
			"detail": "Rollback Test Sokak",
		},
		"paymentMethod": "cash",
	}, nil)
	if rollbackResp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 out of stock, got %d", rollbackResp.Code)
	}

	// Verify Product 1's stock was rolled back to 5 by the MongoDB transaction
	var p1 models.Product
	_ = db.Collection("products").FindOne(context.Background(), bson.M{"_id": prod1ID}).Decode(&p1)
	if p1.Stock != 5 {
		t.Fatalf("expected Product 1 stock to remain 5 after transaction rollback, got %d", p1.Stock)
	}

	// Register a customer and an admin
	regResp := performJSONRequest(r, http.MethodPost, "/auth/register", map[string]interface{}{
		"name":     "Cancel User",
		"email":    "cancel@example.com",
		"password": "CancelPass123!",
	}, nil)
	var regData map[string]interface{}
	_ = json.Unmarshal(regResp.Body.Bytes(), &regData)
	userToken := regData["accessToken"].(string)

	// User creates a valid order of 2 units of Product 1 (stock: 5 -> 3)
	validOrderResp := performJSONRequest(r, http.MethodPost, "/orders", map[string]interface{}{
		"items": []map[string]interface{}{
			{"productId": prod1ID.Hex(), "quantity": 2},
		},
		"customer": map[string]interface{}{
			"title":  "Ev",
			"detail": "İptal Test Sokak",
		},
		"paymentMethod": "cash",
	}, map[string]string{"Authorization": "Bearer " + userToken})
	if validOrderResp.Code != http.StatusCreated {
		t.Fatalf("order create failed: %d", validOrderResp.Code)
	}
	var validOrderData map[string]interface{}
	_ = json.Unmarshal(validOrderResp.Body.Bytes(), &validOrderData)
	orderIDHex := validOrderData["orderId"].(string)

	_ = db.Collection("products").FindOne(context.Background(), bson.M{"_id": prod1ID}).Decode(&p1)
	if p1.Stock != 3 {
		t.Fatalf("expected stock=3 after order creation, got %d", p1.Stock)
	}

	// Cancel the order twice concurrently/sequentially -> stock must be restored ONLY ONCE (3 -> 5, never 7)
	cancel1 := performJSONRequest(r, http.MethodPost, "/orders/"+orderIDHex+"/cancel", nil, map[string]string{
		"Authorization": "Bearer " + userToken,
	})
	if cancel1.Code != http.StatusOK {
		t.Fatalf("first cancel failed: %d %s", cancel1.Code, cancel1.Body.String())
	}
	cancel2 := performJSONRequest(r, http.MethodPost, "/orders/"+orderIDHex+"/cancel", nil, map[string]string{
		"Authorization": "Bearer " + userToken,
	})
	if cancel2.Code != http.StatusOK {
		t.Fatalf("second idempotent cancel failed: %d %s", cancel2.Code, cancel2.Body.String())
	}

	_ = db.Collection("products").FindOne(context.Background(), bson.M{"_id": prod1ID}).Decode(&p1)
	if p1.Stock != 5 {
		t.Fatalf("expected stock=5 after repeated order cancellation, got %d", p1.Stock)
	}

	// Create another order, mark it as "delivered", and verify cancelling a delivered order returns 409 Conflict
	deliveredOrderResp := performJSONRequest(r, http.MethodPost, "/orders", map[string]interface{}{
		"items": []map[string]interface{}{
			{"productId": prod1ID.Hex(), "quantity": 1},
		},
		"customer": map[string]interface{}{
			"title":  "Ev",
			"detail": "Teslim Test Sokak",
		},
		"paymentMethod": "card",
	}, map[string]string{"Authorization": "Bearer " + userToken})
	var delivData map[string]interface{}
	_ = json.Unmarshal(deliveredOrderResp.Body.Bytes(), &delivData)
	delivOrderIDHex := delivData["orderId"].(string)
	delivObjID, _ := primitive.ObjectIDFromHex(delivOrderIDHex)

	_, _ = db.Collection("orders").UpdateOne(context.Background(), bson.M{"_id": delivObjID}, bson.M{
		"$set": bson.M{"status": "delivered"},
	})

	cancelDelivered := performJSONRequest(r, http.MethodPost, "/orders/"+delivOrderIDHex+"/cancel", nil, map[string]string{
		"Authorization": "Bearer " + userToken,
	})
	if cancelDelivered.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when cancelling a delivered order, got %d %s", cancelDelivered.Code, cancelDelivered.Body.String())
	}
}

// 15. Veritabanı kesintisinde 503 davranışı
func TestDatabaseDisconnectionReturns503(t *testing.T) {
	client, _, r := setupTestEnv(t)

	// Disconnect the underlying MongoDB client
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = client.Disconnect(ctx)

	loginResp := performJSONRequest(r, http.MethodPost, "/auth/login", map[string]interface{}{
		"email":    "any@example.com",
		"password": "Password123!",
	}, nil)
	if loginResp.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 Service Unavailable on /auth/login when DB is disconnected, got %d", loginResp.Code)
	}

	orderResp := performJSONRequest(r, http.MethodPost, "/orders", map[string]interface{}{
		"items": []map[string]interface{}{
			{"productId": primitive.NewObjectID().Hex(), "quantity": 1},
		},
		"customer": map[string]interface{}{
			"title":  "Ev",
			"detail": "Adres",
		},
		"paymentMethod": "cash",
	}, nil)
	if orderResp.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 Service Unavailable on /orders when DB is disconnected, got %d", orderResp.Code)
	}
}

// 16. Mobil Uygulama - Go Backend Tam Uçtan Uca (E2E) API Uyumluluk Doğrulaması (16 Akış)
func TestMobileAppFullE2ECompatibilityFlow(t *testing.T) {
	_, db, r := setupTestEnv(t)

	// Seed 2 categories and 2 products (1 normal, 1 campaign + on sale)
	catID := primitive.NewObjectID()
	_, err := db.Collection("categories").InsertOne(context.Background(), bson.M{
		"_id":       catID,
		"name":      "Temel Gıda",
		"isActive":  true,
		"createdAt": time.Now(),
	})
	if err != nil {
		t.Fatalf("seed category failed: %v", err)
	}

	normalProdID := primitive.NewObjectID()
	campaignProdID := primitive.NewObjectID()
	_, err = db.Collection("products").InsertMany(context.Background(), []interface{}{
		bson.M{
			"_id":         normalProdID,
			"name":        "Tam Yağlı Süt 1L",
			"price":       45.00,
			"saleEnabled": false,
			"salePrice":   0.0,
			"stock":       10,
			"category":    []string{"Temel Gıda"},
			"isActive":    true,
			"isCampaign":  false,
			"isDeleted":   false,
			"createdAt":   time.Now(),
		},
		bson.M{
			"_id":         campaignProdID,
			"name":        "Sızma Zeytinyağı 1L",
			"price":       350.00,
			"saleEnabled": true,
			"salePrice":   299.50,
			"stock":       8,
			"category":    []string{"Temel Gıda"},
			"isActive":    true,
			"isCampaign":  true,
			"isDeleted":   false,
			"createdAt":   time.Now(),
		},
	})
	if err != nil {
		t.Fatalf("seed products failed: %v", err)
	}

	// 1) Ürün listeleme (sayfalı ve sayfasız) & tekil ürün detayı
	prodsResp := performJSONRequest(r, http.MethodGet, "/products?page=1&limit=20", nil, nil)
	if prodsResp.Code != http.StatusOK {
		t.Fatalf("GET /products?page=1&limit=20 failed: %d", prodsResp.Code)
	}
	singleProdResp := performJSONRequest(r, http.MethodGet, "/products/"+campaignProdID.Hex(), nil, nil)
	if singleProdResp.Code != http.StatusOK {
		t.Fatalf("GET /products/:id failed: %d", singleProdResp.Code)
	}

	// 2) Kampanyalı ürünler (/products/campaign ve /products/campaigns)
	campResp := performJSONRequest(r, http.MethodGet, "/products/campaign", nil, nil)
	if campResp.Code != http.StatusOK {
		t.Fatalf("GET /products/campaign failed: %d", campResp.Code)
	}
	var campData struct {
		Data []models.Product `json:"data"`
	}
	_ = json.Unmarshal(campResp.Body.Bytes(), &campData)
	if len(campData.Data) != 1 || campData.Data[0].ID != campaignProdID {
		t.Fatalf("expected 1 campaign product, got %+v", campData.Data)
	}

	// 3) Kategoriler
	catResp := performJSONRequest(r, http.MethodGet, "/categories", nil, nil)
	if catResp.Code != http.StatusOK {
		t.Fatalf("GET /categories failed: %d", catResp.Code)
	}

	// 4) Kayıt olma (mobil payload: { name, email, password })
	regResp := performJSONRequest(r, http.MethodPost, "/auth/register", map[string]interface{}{
		"name":     "Mobil Test Kullanıcı",
		"email":    "mobil.e2e@example.com",
		"password": "MobilPassword123!",
	}, nil)
	if regResp.Code != http.StatusCreated {
		t.Fatalf("POST /auth/register failed: %d %s", regResp.Code, regResp.Body.String())
	}

	// 5) Giriş yapma
	loginResp := performJSONRequest(r, http.MethodPost, "/auth/login", map[string]interface{}{
		"email":    "mobil.e2e@example.com",
		"password": "MobilPassword123!",
	}, nil)
	if loginResp.Code != http.StatusOK {
		t.Fatalf("POST /auth/login failed: %d %s", loginResp.Code, loginResp.Body.String())
	}
	var loginData map[string]interface{}
	_ = json.Unmarshal(loginResp.Body.Bytes(), &loginData)
	accessToken := loginData["accessToken"].(string)
	refreshToken := loginData["refreshToken"].(string)

	// 6) Token yenileme
	refreshResp := performJSONRequest(r, http.MethodPost, "/auth/refresh", map[string]interface{}{
		"refreshToken": refreshToken,
	}, nil)
	if refreshResp.Code != http.StatusOK {
		t.Fatalf("POST /auth/refresh failed: %d %s", refreshResp.Code, refreshResp.Body.String())
	}
	var refreshData map[string]interface{}
	_ = json.Unmarshal(refreshResp.Body.Bytes(), &refreshData)
	accessToken = refreshData["accessToken"].(string)
	authHeader := map[string]string{"Authorization": "Bearer " + accessToken}

	// 7) Profil görüntüleme ve düzenleme (GET /auth/me & PUT /auth/me)
	putMeResp := performJSONRequest(r, http.MethodPut, "/auth/me", map[string]interface{}{
		"name":  "Mobil Güncel İsim",
		"phone": "05321234567",
	}, authHeader)
	if putMeResp.Code != http.StatusOK {
		t.Fatalf("PUT /auth/me failed: %d %s", putMeResp.Code, putMeResp.Body.String())
	}
	getMeResp := performJSONRequest(r, http.MethodGet, "/auth/me", nil, authHeader)
	if getMeResp.Code != http.StatusOK {
		t.Fatalf("GET /auth/me failed: %d", getMeResp.Code)
	}

	// 8) Adres yönetimi (Ekleme, Listeleme, Güncelleme, Silme)
	createAddr1 := performJSONRequest(r, http.MethodPost, "/user/addresses", map[string]interface{}{
		"title":     "Ev Adresi",
		"detail":    "Bağdat Cad. No:100 Kadıköy",
		"note":      "Kat 3",
		"isDefault": true,
	}, authHeader)
	if createAddr1.Code != http.StatusCreated {
		t.Fatalf("POST /user/addresses failed: %d %s", createAddr1.Code, createAddr1.Body.String())
	}
	var addr1 map[string]interface{}
	_ = json.Unmarshal(createAddr1.Body.Bytes(), &addr1)
	addr1ID := addr1["id"].(string)

	createAddr2 := performJSONRequest(r, http.MethodPost, "/user/addresses", map[string]interface{}{
		"title":     "İş Adresi",
		"detail":    "Levent No:20",
		"isDefault": false,
	}, authHeader)
	var addr2 map[string]interface{}
	_ = json.Unmarshal(createAddr2.Body.Bytes(), &addr2)
	addr2ID := addr2["id"].(string)

	updateAddr1 := performJSONRequest(r, http.MethodPut, "/user/addresses/"+addr1ID, map[string]interface{}{
		"title":     "Ev Adresi (Güncel)",
		"detail":    "Bağdat Cad. No:102 Kadıköy",
		"note":      "Kat 4",
		"isDefault": true,
	}, authHeader)
	if updateAddr1.Code != http.StatusOK {
		t.Fatalf("PUT /user/addresses/:id failed: %d %s", updateAddr1.Code, updateAddr1.Body.String())
	}

	delAddr2 := performJSONRequest(r, http.MethodDelete, "/user/addresses/"+addr2ID, nil, authHeader)
	if delAddr2.Code != http.StatusOK {
		t.Fatalf("DELETE /user/addresses/:id failed: %d", delAddr2.Code)
	}

	listAddrs := performJSONRequest(r, http.MethodGet, "/user/addresses", nil, authHeader)
	if listAddrs.Code != http.StatusOK {
		t.Fatalf("GET /user/addresses failed: %d", listAddrs.Code)
	}

	// 9) Favoriler (Ekleme, Listeleme, Silme)
	addFav := performJSONRequest(r, http.MethodPost, "/user/favorites", map[string]interface{}{
		"productId": campaignProdID.Hex(),
	}, authHeader)
	if addFav.Code != http.StatusOK {
		t.Fatalf("POST /user/favorites failed: %d %s", addFav.Code, addFav.Body.String())
	}
	getFavs := performJSONRequest(r, http.MethodGet, "/user/favorites", nil, authHeader)
	if getFavs.Code != http.StatusOK {
		t.Fatalf("GET /user/favorites failed: %d", getFavs.Code)
	}
	delFav := performJSONRequest(r, http.MethodDelete, "/user/favorites/"+campaignProdID.Hex(), nil, authHeader)
	if delFav.Code != http.StatusOK {
		t.Fatalf("DELETE /user/favorites/:productId failed: %d", delFav.Code)
	}

	// 10, 11 & 13) Sepet -> Üye siparişi + Kapıda Nakit Ödeme ("cash")
	memberOrderResp := performJSONRequest(r, http.MethodPost, "/orders", map[string]interface{}{
		"items": []map[string]interface{}{
			{"productId": normalProdID.Hex(), "name": "Tam Yağlı Süt 1L", "price": 45.0, "quantity": 2},
			{"productId": campaignProdID.Hex(), "name": "Sızma Zeytinyağı 1L", "price": 299.5, "quantity": 1},
		},
		"customer": map[string]interface{}{
			"title":  "Ev Adresi (Güncel)",
			"detail": "Bağdat Cad. No:102 Kadıköy",
			"note":   "Kat 4",
		},
		"paymentMethod": map[string]interface{}{
			"id":    "cash",
			"label": "Kapıda Nakit",
		},
	}, map[string]string{
		"Authorization":   "Bearer " + accessToken,
		"Idempotency-Key": "e2e-member-order-key-1",
	})
	if memberOrderResp.Code != http.StatusCreated {
		t.Fatalf("member order creation failed: %d %s", memberOrderResp.Code, memberOrderResp.Body.String())
	}
	var memberOrderData map[string]interface{}
	_ = json.Unmarshal(memberOrderResp.Body.Bytes(), &memberOrderData)
	memberOrderID := memberOrderData["id"].(string)
	if memberOrderData["totalPrice"].(float64) != 389.50 {
		t.Fatalf("expected member order totalPrice 389.50, got %v", memberOrderData["totalPrice"])
	}

	// 12 & 14) Misafir siparişi + Kapıda Kart ile Ödeme ("card")
	guestOrderResp := performJSONRequest(r, http.MethodPost, "/orders", map[string]interface{}{
		"items": []map[string]interface{}{
			{"productId": normalProdID.Hex(), "name": "Tam Yağlı Süt 1L", "price": 45.0, "quantity": 1},
		},
		"customer": map[string]interface{}{
			"title":  "Misafir Ev",
			"detail": "Beşiktaş Çarşı No:5",
			"phone":  "05441112233",
		},
		"paymentMethod": map[string]interface{}{
			"id":    "card",
			"label": "Kapıda Kredi Kartı",
		},
	}, map[string]string{
		"Idempotency-Key": "e2e-guest-order-key-1",
	})
	if guestOrderResp.Code != http.StatusCreated {
		t.Fatalf("guest order creation failed: %d %s", guestOrderResp.Code, guestOrderResp.Body.String())
	}

	// 15) Sipariş geçmişi (GET /user/orders yalnızca üyenin kendi siparişini döndürür)
	historyResp := performJSONRequest(r, http.MethodGet, "/user/orders", nil, authHeader)
	if historyResp.Code != http.StatusOK {
		t.Fatalf("GET /user/orders failed: %d", historyResp.Code)
	}
	var historyData struct {
		Data []models.Order `json:"data"`
	}
	_ = json.Unmarshal(historyResp.Body.Bytes(), &historyData)
	if len(historyData.Data) != 1 || historyData.Data[0].ID.Hex() != memberOrderID {
		t.Fatalf("expected 1 order in user history matching %s, got %+v", memberOrderID, historyData.Data)
	}

	// 16) Sipariş iptali ve stok iadesi
	cancelResp := performJSONRequest(r, http.MethodPost, "/orders/"+memberOrderID+"/cancel", nil, authHeader)
	if cancelResp.Code != http.StatusOK {
		t.Fatalf("POST /orders/:id/cancel failed: %d %s", cancelResp.Code, cancelResp.Body.String())
	}

	var campProdAfter models.Product
	_ = db.Collection("products").FindOne(context.Background(), bson.M{"_id": campaignProdID}).Decode(&campProdAfter)
	if campProdAfter.Stock != 8 {
		t.Fatalf("expected campaign product stock to be restored to 8 after cancellation, got %d", campProdAfter.Stock)
	}
}
