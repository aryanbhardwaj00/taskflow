package service_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/blockaryan/taskflow/internal/config"
	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/model"
	"github.com/blockaryan/taskflow/internal/queue"
	"github.com/blockaryan/taskflow/internal/repository"
	"github.com/blockaryan/taskflow/internal/service"
)

// MockUserRepository implements repository.UserRepository for testing.
type MockUserRepository struct {
	mock.Mock
}

func (m *MockUserRepository) Create(ctx context.Context, user *model.User) error {
	args := m.Called(ctx, user)
	return args.Error(0)
}

func (m *MockUserRepository) GetByEmail(ctx context.Context, email string) (*model.User, error) {
	args := m.Called(ctx, email)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*model.User), args.Error(1)
}

func (m *MockUserRepository) GetByID(ctx context.Context, id uuid.UUID) (*model.User, error) {
	args := m.Called(ctx, id)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*model.User), args.Error(1)
}

// MockAuthSessionRepository implements repository.AuthSessionRepository for isolated service tests.
type MockAuthSessionRepository struct {
	mock.Mock
}

func (m *MockAuthSessionRepository) CreateSession(ctx context.Context, userID, sessionID uuid.UUID, tokenHash string, now, rtExpiresAt, sessionExpiresAt time.Time) error {
	args := m.Called(ctx, userID, sessionID, tokenHash, now, rtExpiresAt, sessionExpiresAt)
	return args.Error(0)
}

func (m *MockAuthSessionRepository) GetRefreshSessionState(ctx context.Context, tokenHash string) (*repository.RefreshSessionState, error) {
	args := m.Called(ctx, tokenHash)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*repository.RefreshSessionState), args.Error(1)
}

func (m *MockAuthSessionRepository) RotateRefreshToken(ctx context.Context, params repository.RotateRefreshTokenParams) (*repository.RotateRefreshTokenResult, error) {
	args := m.Called(ctx, params)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*repository.RotateRefreshTokenResult), args.Error(1)
}

func (m *MockAuthSessionRepository) RevokeSessionByToken(ctx context.Context, tokenHash string, now time.Time) (*repository.RevokeSessionResult, error) {
	args := m.Called(ctx, tokenHash, now)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*repository.RevokeSessionResult), args.Error(1)
}

func defaultTestJWTConfig() config.JWTConfig {
	return config.JWTConfig{
		Secret:          "test-secret-key-32-bytes-long!!",
		AccessTokenTTL:  15 * time.Minute,
		RefreshTokenTTL: 7 * 24 * time.Hour,
		SessionTTL:      30 * 24 * time.Hour,
	}
}

func setupAuthTestWithMiniRedis(t *testing.T) (*miniredis.Miniredis, *infra.RedisClient, *MockUserRepository, service.AuthService) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() {
		_ = rdb.Close()
		mr.Close()
	})

	redisClient := &infra.RedisClient{Client: rdb}
	mockUserRepo := new(MockUserRepository)
	sessionRepo := repository.NewRedisAuthSessionRepository(redisClient)
	authSvc := service.NewAuthService(mockUserRepo, defaultTestJWTConfig(), sessionRepo, nil, nil, nil)
	return mr, redisClient, mockUserRepo, authSvc
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func newTestUser(email, password string) *model.User {
	hash, _ := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	return &model.User{
		ID:           uuid.New(),
		Email:        email,
		PasswordHash: string(hash),
		Role:         "member",
	}
}

// TestRegister tests the Register business logic using table-driven tests.
func TestRegister(t *testing.T) {
	ctx := context.Background()
	jwtCfg := defaultTestJWTConfig()

	testCases := []struct {
		name          string
		email         string
		password      string
		setupMock     func(mockRepo *MockUserRepository)
		expectedErr   error
		checkResponse func(t *testing.T, user *model.User)
	}{
		{
			name:     "Success: valid registration",
			email:    "Ryan@Example.COM",
			password: "ValidPassword123",
			setupMock: func(mockRepo *MockUserRepository) {
				mockRepo.On("Create", mock.Anything, mock.MatchedBy(func(u *model.User) bool {
					return u.Email == "ryan@example.com" &&
						bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte("ValidPassword123")) == nil
				})).Return(nil)
			},
			expectedErr: nil,
			checkResponse: func(t *testing.T, user *model.User) {
				assert.NotNil(t, user)
				assert.Equal(t, "ryan@example.com", user.Email)
				assert.Equal(t, "member", user.Role)
			},
		},
		{
			name:        "Failure: empty email",
			email:       "   ",
			password:    "ValidPassword123",
			setupMock:   func(mockRepo *MockUserRepository) {},
			expectedErr: service.ErrInvalidEmail,
			checkResponse: func(t *testing.T, user *model.User) {
				assert.Nil(t, user)
			},
		},
		{
			name:        "Failure: password too short (< 8 chars)",
			email:       "ryan@example.com",
			password:    "short",
			setupMock:   func(mockRepo *MockUserRepository) {},
			expectedErr: service.ErrPasswordTooWeak,
			checkResponse: func(t *testing.T, user *model.User) {
				assert.Nil(t, user)
			},
		},
		{
			name:     "Failure: duplicate email",
			email:    "ryan@example.com",
			password: "ValidPassword123",
			setupMock: func(mockRepo *MockUserRepository) {
				mockRepo.On("Create", mock.Anything, mock.Anything).Return(repository.ErrDuplicateEmail)
			},
			expectedErr: repository.ErrDuplicateEmail,
			checkResponse: func(t *testing.T, user *model.User) {
				assert.Nil(t, user)
			},
		},
		{
			name:     "Failure: unexpected repository error",
			email:    "ryan@example.com",
			password: "ValidPassword123",
			setupMock: func(mockRepo *MockUserRepository) {
				mockRepo.On("Create", mock.Anything, mock.Anything).Return(errors.New("database connection refused"))
			},
			expectedErr: errors.New("database connection refused"),
			checkResponse: func(t *testing.T, user *model.User) {
				assert.Nil(t, user)
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mockRepo := new(MockUserRepository)
			tc.setupMock(mockRepo)

			authSvc := service.NewAuthService(mockRepo, jwtCfg, nil, nil, nil, nil)
			user, err := authSvc.Register(ctx, tc.email, tc.password)

			if tc.expectedErr != nil {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tc.expectedErr.Error())
			} else {
				assert.NoError(t, err)
			}

			tc.checkResponse(t, user)
			mockRepo.AssertExpectations(t)
		})
	}
}

func TestAuthService_JWTValidation(t *testing.T) {
	jwtCfg := defaultTestJWTConfig()
	mockUserRepo := new(MockUserRepository)
	mockSessionRepo := new(MockAuthSessionRepository)
	authSvc := service.NewAuthService(mockUserRepo, jwtCfg, mockSessionRepo, nil, nil, nil)

	userID := uuid.New()
	sessionID := uuid.New()

	t.Run("Valid HS256 JWT passes and extracts claims including SessionID", func(t *testing.T) {
		now := time.Now().UTC()
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, &service.UserClaims{
			UserID:    userID,
			SessionID: sessionID,
			Email:     "ryan@example.com",
			Role:      "member",
			RegisteredClaims: jwt.RegisteredClaims{
				Subject:   userID.String(),
				IssuedAt:  jwt.NewNumericDate(now),
				ExpiresAt: jwt.NewNumericDate(now.Add(15 * time.Minute)),
			},
		})
		signed, err := token.SignedString([]byte(jwtCfg.Secret))
		require.NoError(t, err)

		claims, err := authSvc.ValidateToken(signed)
		require.NoError(t, err)
		assert.Equal(t, userID, claims.UserID)
		assert.Equal(t, sessionID, claims.SessionID)
		assert.Equal(t, "ryan@example.com", claims.Email)
		assert.Equal(t, "member", claims.Role)
	})

	t.Run("Expired access token returns ErrTokenExpired", func(t *testing.T) {
		now := time.Now().UTC()
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, &service.UserClaims{
			UserID:    userID,
			SessionID: sessionID,
			Email:     "ryan@example.com",
			Role:      "member",
			RegisteredClaims: jwt.RegisteredClaims{
				Subject:   userID.String(),
				IssuedAt:  jwt.NewNumericDate(now.Add(-20 * time.Minute)),
				ExpiresAt: jwt.NewNumericDate(now.Add(-5 * time.Minute)),
			},
		})
		signed, err := token.SignedString([]byte(jwtCfg.Secret))
		require.NoError(t, err)

		_, err = authSvc.ValidateToken(signed)
		require.ErrorIs(t, err, service.ErrTokenExpired)
	})

	t.Run("Tampered JWT signature returns ErrInvalidToken", func(t *testing.T) {
		now := time.Now().UTC()
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, &service.UserClaims{
			UserID:    userID,
			SessionID: sessionID,
			Email:     "ryan@example.com",
			Role:      "member",
			RegisteredClaims: jwt.RegisteredClaims{
				ExpiresAt: jwt.NewNumericDate(now.Add(15 * time.Minute)),
			},
		})
		signed, err := token.SignedString([]byte(jwtCfg.Secret))
		require.NoError(t, err)

		parts := strings.Split(signed, ".")
		require.Len(t, parts, 3)
		tampered := parts[0] + "." + parts[1] + ".tamperedsignature"

		_, err = authSvc.ValidateToken(tampered)
		require.ErrorIs(t, err, service.ErrInvalidToken)
	})

	t.Run("Unexpected signing algorithms (HS384, RS256, none) are rejected", func(t *testing.T) {
		now := time.Now().UTC()
		claims := &service.UserClaims{
			UserID:    userID,
			SessionID: sessionID,
			Email:     "ryan@example.com",
			Role:      "member",
			RegisteredClaims: jwt.RegisteredClaims{
				ExpiresAt: jwt.NewNumericDate(now.Add(15 * time.Minute)),
			},
		}

		// HS384 (same HMAC family, must be rejected when strictly enforcing HS256)
		hs384Token, err := jwt.NewWithClaims(jwt.SigningMethodHS384, claims).SignedString([]byte(jwtCfg.Secret))
		require.NoError(t, err)
		_, err = authSvc.ValidateToken(hs384Token)
		require.ErrorIs(t, err, service.ErrInvalidToken)

		// none algorithm
		noneToken, err := jwt.NewWithClaims(jwt.SigningMethodNone, claims).SignedString(jwt.UnsafeAllowNoneSignatureType)
		require.NoError(t, err)
		_, err = authSvc.ValidateToken(noneToken)
		require.ErrorIs(t, err, service.ErrInvalidToken)

		// RS256 algorithm
		privKey, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)
		rs256Token, err := jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(privKey)
		require.NoError(t, err)
		_, err = authSvc.ValidateToken(rs256Token)
		require.ErrorIs(t, err, service.ErrInvalidToken)
	})

	t.Run("Token missing required session_id or exp claim is rejected", func(t *testing.T) {
		now := time.Now().UTC()
		noExp, err := jwt.NewWithClaims(jwt.SigningMethodHS256, &service.UserClaims{
			UserID:    userID,
			SessionID: sessionID,
			Email:     "ryan@example.com",
			Role:      "member",
		}).SignedString([]byte(jwtCfg.Secret))
		require.NoError(t, err)
		_, err = authSvc.ValidateToken(noExp)
		require.ErrorIs(t, err, service.ErrInvalidToken)

		noSession, err := jwt.NewWithClaims(jwt.SigningMethodHS256, &service.UserClaims{
			UserID: userID,
			Email:  "ryan@example.com",
			Role:   "member",
			RegisteredClaims: jwt.RegisteredClaims{
				ExpiresAt: jwt.NewNumericDate(now.Add(15 * time.Minute)),
			},
		}).SignedString([]byte(jwtCfg.Secret))
		require.NoError(t, err)
		_, err = authSvc.ValidateToken(noSession)
		require.ErrorIs(t, err, service.ErrInvalidToken)
	})
}

func TestAuthService_LoginHashesTokenAndCreatesSession(t *testing.T) {
	ctx := context.Background()
	mr, redisClient, mockUserRepo, authSvc := setupAuthTestWithMiniRedis(t)

	password := "StrongPass123!"
	user := newTestUser("alice@example.com", password)
	mockUserRepo.On("GetByEmail", mock.Anything, "alice@example.com").Return(user, nil)

	pair, returnedUser, err := authSvc.Login(ctx, "Alice@Example.com", password)
	require.NoError(t, err)
	assert.Equal(t, user.ID, returnedUser.ID)
	assert.NotEmpty(t, pair.AccessToken)
	assert.NotEmpty(t, pair.RefreshToken)

	// Access token contains valid claims and session_id
	claims, err := authSvc.ValidateToken(pair.AccessToken)
	require.NoError(t, err)
	assert.Equal(t, user.ID, claims.UserID)
	assert.NotEqual(t, uuid.Nil, claims.SessionID)

	// Raw token must NOT exist in Redis; SHA-256 hash MUST exist
	assert.False(t, mr.Exists("refreshtoken:"+pair.RefreshToken))
	assert.False(t, mr.Exists(repository.RefreshTokenKey(pair.RefreshToken)))

	tokenHash := sha256Hex(pair.RefreshToken)
	rtKey := repository.RefreshTokenKey(tokenHash)
	sessKey := repository.SessionKey(claims.SessionID)
	assert.True(t, mr.Exists(rtKey))
	assert.True(t, mr.Exists(sessKey))

	rtMap, err := redisClient.Client.HGetAll(ctx, rtKey).Result()
	require.NoError(t, err)
	assert.Equal(t, user.ID.String(), rtMap["user_id"])
	assert.Equal(t, claims.SessionID.String(), rtMap["session_id"])
	assert.Equal(t, "active", rtMap["status"])

	sessMap, err := redisClient.Client.HGetAll(ctx, sessKey).Result()
	require.NoError(t, err)
	assert.Equal(t, user.ID.String(), sessMap["user_id"])
	assert.Equal(t, "active", sessMap["status"])
	assert.Equal(t, tokenHash, sessMap["current_token_hash"])
	assert.Equal(t, "0", sessMap["rotation_count"])

	// TTLs must be set
	assert.Greater(t, mr.TTL(rtKey), time.Duration(0))
	assert.Greater(t, mr.TTL(sessKey), time.Duration(0))
	mockUserRepo.AssertExpectations(t)
}

func TestAuthService_RefreshRotationAndReuseDetection(t *testing.T) {
	ctx := context.Background()
	mr, redisClient, mockUserRepo, authSvc := setupAuthTestWithMiniRedis(t)

	password := "StrongPass123!"
	user := newTestUser("bob@example.com", password)
	mockUserRepo.On("GetByEmail", mock.Anything, "bob@example.com").Return(user, nil)
	mockUserRepo.On("GetByID", mock.Anything, user.ID).Return(user, nil)

	loginPair, _, err := authSvc.Login(ctx, "bob@example.com", password)
	require.NoError(t, err)

	claims1, err := authSvc.ValidateToken(loginPair.AccessToken)
	require.NoError(t, err)

	// Rotate 1: succeeds and returns new token pair within the same session
	rot1Pair, err := authSvc.RefreshToken(ctx, loginPair.RefreshToken)
	require.NoError(t, err)
	assert.NotEqual(t, loginPair.RefreshToken, rot1Pair.RefreshToken)

	claims2, err := authSvc.ValidateToken(rot1Pair.AccessToken)
	require.NoError(t, err)
	assert.Equal(t, claims1.SessionID, claims2.SessionID)

	// Old token is retained as "used" with TTL matching session expiration
	oldKey := repository.RefreshTokenKey(sha256Hex(loginPair.RefreshToken))
	assert.True(t, mr.Exists(oldKey))
	assert.Equal(t, "used", mr.HGet(oldKey, "status"))
	assert.Greater(t, mr.TTL(oldKey), 29*24*time.Hour)

	// Replaying the old token triggers reuse detection & revokes the session family
	_, err = authSvc.RefreshToken(ctx, loginPair.RefreshToken)
	require.ErrorIs(t, err, service.ErrRefreshTokenReused)
	assert.Equal(t, "revoked", mr.HGet(repository.SessionKey(claims1.SessionID), "status"))

	// New replacement token from rot1 is now also rejected because family is revoked
	_, err = authSvc.RefreshToken(ctx, rot1Pair.RefreshToken)
	require.ErrorIs(t, err, service.ErrSessionRevoked)

	// Unknown token does NOT affect a separate valid session
	loginPair2, _, err := authSvc.Login(ctx, "bob@example.com", password)
	require.NoError(t, err)
	_, err = authSvc.RefreshToken(ctx, "completely-unknown-token-value")
	require.ErrorIs(t, err, service.ErrInvalidToken)

	rot2Pair, err := authSvc.RefreshToken(ctx, loginPair2.RefreshToken)
	require.NoError(t, err)
	assert.NotEmpty(t, rot2Pair.AccessToken)
	_ = redisClient
}

func TestAuthService_MultipleIndependentSessionsAndLogout(t *testing.T) {
	ctx := context.Background()
	mr, _, mockUserRepo, authSvc := setupAuthTestWithMiniRedis(t)

	password := "StrongPass123!"
	user := newTestUser("carol@example.com", password)
	mockUserRepo.On("GetByEmail", mock.Anything, "carol@example.com").Return(user, nil)
	mockUserRepo.On("GetByID", mock.Anything, user.ID).Return(user, nil)

	session1, _, err := authSvc.Login(ctx, "carol@example.com", password)
	require.NoError(t, err)
	session2, _, err := authSvc.Login(ctx, "carol@example.com", password)
	require.NoError(t, err)

	c1, err := authSvc.ValidateToken(session1.AccessToken)
	require.NoError(t, err)
	c2, err := authSvc.ValidateToken(session2.AccessToken)
	require.NoError(t, err)
	assert.NotEqual(t, c1.SessionID, c2.SessionID)

	// Logout session1
	require.NoError(t, authSvc.Logout(ctx, session1.RefreshToken))
	assert.Equal(t, "revoked", mr.HGet(repository.SessionKey(c1.SessionID), "status"))

	// Session1 refresh is rejected
	_, err = authSvc.RefreshToken(ctx, session1.RefreshToken)
	require.ErrorIs(t, err, service.ErrSessionRevoked)

	// Stateless access token from session1 remains valid until natural 15m expiry (Option A)
	_, err = authSvc.ValidateToken(session1.AccessToken)
	require.NoError(t, err)

	// Idempotent repeat logout & unknown logout succeed cleanly without creating keys
	require.NoError(t, authSvc.Logout(ctx, session1.RefreshToken))
	require.NoError(t, authSvc.Logout(ctx, "nonexistent-refresh-token"))
	assert.False(t, mr.Exists(repository.RefreshTokenKey(sha256Hex("nonexistent-refresh-token"))))

	// Session2 remains completely unaffected
	assert.Equal(t, "active", mr.HGet(repository.SessionKey(c2.SessionID), "status"))
	rotated2, err := authSvc.RefreshToken(ctx, session2.RefreshToken)
	require.NoError(t, err)
	assert.NotEmpty(t, rotated2.RefreshToken)
}

func TestAuthService_ExpiredRefreshTokenDoesNotRevokeSession(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() {
		_ = rdb.Close()
		mr.Close()
	})

	cfg := config.JWTConfig{
		Secret:          "test-secret-key-32-bytes-long!!",
		AccessTokenTTL:  2 * time.Second,
		RefreshTokenTTL: 2 * time.Second,
		SessionTTL:      10 * time.Second,
	}

	mockUserRepo := new(MockUserRepository)
	user := newTestUser("dave@example.com", "StrongPass123!")
	mockUserRepo.On("GetByEmail", mock.Anything, "dave@example.com").Return(user, nil)
	mockUserRepo.On("GetByID", mock.Anything, user.ID).Return(user, nil)

	sessionRepo := repository.NewRedisAuthSessionRepository(&infra.RedisClient{Client: rdb})
	authSvc := service.NewAuthService(mockUserRepo, cfg, sessionRepo, nil, nil, nil)

	pair, _, err := authSvc.Login(ctx, "dave@example.com", "StrongPass123!")
	require.NoError(t, err)
	claims, err := authSvc.ValidateToken(pair.AccessToken)
	require.NoError(t, err)

	// Move Redis hash expiration timestamp into the past (simulate token expired while session still active)
	rtKey := repository.RefreshTokenKey(sha256Hex(pair.RefreshToken))
	mr.HSet(rtKey, "expires_at", fmt.Sprintf("%d", time.Now().UTC().Add(-1*time.Minute).Unix()))

	_, err = authSvc.RefreshToken(ctx, pair.RefreshToken)
	require.ErrorIs(t, err, service.ErrTokenExpired)

	// Session must NOT be marked revoked on an expired active token
	assert.Equal(t, "active", mr.HGet(repository.SessionKey(claims.SessionID), "status"))
}

func TestAuthService_AbsoluteSessionCapOnTokens(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() {
		_ = rdb.Close()
		mr.Close()
	})

	cfg := config.JWTConfig{
		Secret:          "test-secret-key-32-bytes-long!!",
		AccessTokenTTL:  15 * time.Minute,
		RefreshTokenTTL: 7 * 24 * time.Hour,
		SessionTTL:      30 * 24 * time.Hour,
	}

	mockUserRepo := new(MockUserRepository)
	user := newTestUser("eve@example.com", "StrongPass123!")
	mockUserRepo.On("GetByEmail", mock.Anything, "eve@example.com").Return(user, nil)
	mockUserRepo.On("GetByID", mock.Anything, user.ID).Return(user, nil)

	sessionRepo := repository.NewRedisAuthSessionRepository(&infra.RedisClient{Client: rdb})
	authSvc := service.NewAuthService(mockUserRepo, cfg, sessionRepo, nil, nil, nil)

	pair, _, err := authSvc.Login(ctx, "eve@example.com", "StrongPass123!")
	require.NoError(t, err)
	claims, err := authSvc.ValidateToken(pair.AccessToken)
	require.NoError(t, err)

	// Force absolute session expiry to only 60 seconds from now (much shorter than AccessTokenTTL & RefreshTokenTTL)
	sessKey := repository.SessionKey(claims.SessionID)
	cappedSessExp := time.Now().UTC().Add(60 * time.Second).Unix()
	mr.HSet(sessKey, "expires_at", fmt.Sprintf("%d", cappedSessExp))

	rotPair, err := authSvc.RefreshToken(ctx, pair.RefreshToken)
	require.NoError(t, err)

	// Access token exp must be capped at cappedSessExp (not +15m)
	rotClaims, err := authSvc.ValidateToken(rotPair.AccessToken)
	require.NoError(t, err)
	assert.LessOrEqual(t, rotClaims.ExpiresAt.Unix(), cappedSessExp)

	// New refresh token expires_at must be capped at cappedSessExp (not +7d), and session expires_at unchanged
	newRTKey := repository.RefreshTokenKey(sha256Hex(rotPair.RefreshToken))
	assert.Equal(t, fmt.Sprintf("%d", cappedSessExp), mr.HGet(newRTKey, "expires_at"))
	assert.Equal(t, fmt.Sprintf("%d", cappedSessExp), mr.HGet(sessKey, "expires_at"))
}

func TestAuthService_ConcurrentRefreshAllowsAtMostOneSuccess(t *testing.T) {
	ctx := context.Background()
	mr, _, mockUserRepo, authSvc := setupAuthTestWithMiniRedis(t)

	user := newTestUser("frank@example.com", "StrongPass123!")
	mockUserRepo.On("GetByEmail", mock.Anything, "frank@example.com").Return(user, nil)
	mockUserRepo.On("GetByID", mock.Anything, user.ID).Return(user, nil)

	loginPair, _, err := authSvc.Login(ctx, "frank@example.com", "StrongPass123!")
	require.NoError(t, err)
	claims, err := authSvc.ValidateToken(loginPair.AccessToken)
	require.NoError(t, err)

	const workers = 10
	var successes atomic.Int32
	var startWG sync.WaitGroup
	startWG.Add(1)

	var doneWG sync.WaitGroup
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		doneWG.Add(1)
		go func() {
			defer doneWG.Done()
			startWG.Wait()
			_, err := authSvc.RefreshToken(ctx, loginPair.RefreshToken)
			if err == nil {
				successes.Add(1)
			}
			errs <- err
		}()
	}

	startWG.Done()
	doneWG.Wait()
	close(errs)

	assert.Equal(t, int32(1), successes.Load(), "exactly one concurrent refresh should succeed")
	// Competing request(s) hitting the now-used token revoke the session family
	assert.Equal(t, "revoked", mr.HGet(repository.SessionKey(claims.SessionID), "status"))
}

func TestAuthService_InfrastructureFailuresAndNoPartialRotation(t *testing.T) {
	ctx := context.Background()
	jwtCfg := defaultTestJWTConfig()

	t.Run("Redis failure during refresh returns ErrServiceUnavailable", func(t *testing.T) {
		mockUserRepo := new(MockUserRepository)
		mockSessionRepo := new(MockAuthSessionRepository)
		authSvc := service.NewAuthService(mockUserRepo, jwtCfg, mockSessionRepo, nil, nil, nil)

		raw := "some-refresh-token"
		mockSessionRepo.On("GetRefreshSessionState", mock.Anything, sha256Hex(raw)).
			Return(nil, repository.ErrRedisUnavailable)

		_, err := authSvc.RefreshToken(ctx, raw)
		require.ErrorIs(t, err, service.ErrServiceUnavailable)
		mockSessionRepo.AssertExpectations(t)
	})

	t.Run("PostgreSQL failure during refresh returns ErrServiceUnavailable without rotating Redis", func(t *testing.T) {
		mr, _, mockUserRepo, authSvc := setupAuthTestWithMiniRedis(t)

		user := newTestUser("grace@example.com", "StrongPass123!")
		mockUserRepo.On("GetByEmail", mock.Anything, "grace@example.com").Return(user, nil).Once()
		mockUserRepo.On("GetByID", mock.Anything, user.ID).Return(nil, errors.New("postgres connection refused")).Once()

		loginPair, _, err := authSvc.Login(ctx, "grace@example.com", "StrongPass123!")
		require.NoError(t, err)

		_, err = authSvc.RefreshToken(ctx, loginPair.RefreshToken)
		require.ErrorIs(t, err, service.ErrServiceUnavailable)

		// Old token must still be active in Redis (not marked used / not rotated)
		rtKey := repository.RefreshTokenKey(sha256Hex(loginPair.RefreshToken))
		assert.Equal(t, "active", mr.HGet(rtKey, "status"))
	})

	t.Run("Failed replacement token registration leaves old state unrotated", func(t *testing.T) {
		mockUserRepo := new(MockUserRepository)
		mockSessionRepo := new(MockAuthSessionRepository)
		authSvc := service.NewAuthService(mockUserRepo, jwtCfg, mockSessionRepo, nil, nil, nil)

		user := newTestUser("heidi@example.com", "StrongPass123!")
		sessionID := uuid.New()
		raw := "valid-raw-token"
		oldHash := sha256Hex(raw)
		future := time.Now().UTC().Add(1 * time.Hour).Unix()

		mockSessionRepo.On("GetRefreshSessionState", mock.Anything, oldHash).Return(&repository.RefreshSessionState{
			UserID:           user.ID,
			SessionID:        sessionID,
			TokenStatus:      "active",
			TokenExpiresAt:   future,
			SessionStatus:    "active",
			SessionExpiresAt: future,
			CurrentTokenHash: oldHash,
		}, nil)
		mockUserRepo.On("GetByID", mock.Anything, user.ID).Return(user, nil)
		mockSessionRepo.On("RotateRefreshToken", mock.Anything, mock.AnythingOfType("repository.RotateRefreshTokenParams")).
			Return(nil, repository.ErrTokenConflict)

		pair, err := authSvc.RefreshToken(ctx, raw)
		assert.Nil(t, pair)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "conflict")
	})
}

// MockUserEventPublisher implements queue.UserEventPublisher for unit testing.
type MockUserEventPublisher struct {
	mock.Mock
}

func (m *MockUserEventPublisher) PublishUserEvent(ctx context.Context, event queue.UserEvent) error {
	args := m.Called(ctx, event)
	return args.Error(0)
}

func (m *MockUserEventPublisher) Close() error {
	args := m.Called()
	return args.Error(0)
}

func TestAuthService_RegisterPublishesUserEvent(t *testing.T) {
	ctx := context.Background()
	jwtCfg := defaultTestJWTConfig()

	t.Run("Success: Register publishes user.registered event", func(t *testing.T) {
		mockRepo := new(MockUserRepository)
		mockPub := new(MockUserEventPublisher)

		mockRepo.On("Create", mock.Anything, mock.AnythingOfType("*model.User")).Return(nil)
		mockPub.On("PublishUserEvent", mock.Anything, mock.MatchedBy(func(ev queue.UserEvent) bool {
			return ev.EventType == queue.EventUserRegistered &&
				ev.Email == "newuser@example.com" &&
				ev.Role == "member" &&
				ev.EventID != uuid.Nil
		})).Return(nil)

		authSvc := service.NewAuthService(mockRepo, jwtCfg, nil, mockPub, nil, nil)
		user, err := authSvc.Register(ctx, "NewUser@Example.com", "StrongPass123")

		require.NoError(t, err)
		assert.NotNil(t, user)
		mockRepo.AssertExpectations(t)
		mockPub.AssertExpectations(t)
	})

	t.Run("Resilience: Register fails open when queue publish fails", func(t *testing.T) {
		mockRepo := new(MockUserRepository)
		mockPub := new(MockUserEventPublisher)

		mockRepo.On("Create", mock.Anything, mock.AnythingOfType("*model.User")).Return(nil)
		mockPub.On("PublishUserEvent", mock.Anything, mock.AnythingOfType("queue.UserEvent")).
			Return(errors.New("rabbitmq unavailable"))

		authSvc := service.NewAuthService(mockRepo, jwtCfg, nil, mockPub, nil, nil)
		user, err := authSvc.Register(ctx, "resilient@example.com", "StrongPass123")

		require.NoError(t, err)
		assert.NotNil(t, user)
		mockRepo.AssertExpectations(t)
		mockPub.AssertExpectations(t)
	})
}
