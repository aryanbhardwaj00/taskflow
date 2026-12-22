package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/blockaryan/taskflow/internal/config"
	"github.com/blockaryan/taskflow/internal/model"
	"github.com/blockaryan/taskflow/internal/queue"
	"github.com/blockaryan/taskflow/internal/repository"
)

var (
	ErrInvalidEmail       = errors.New("invalid email address")
	ErrPasswordTooWeak    = errors.New("password must be at least 8 characters long")
	ErrInvalidCredentials = errors.New("invalid email or password")
	ErrInvalidToken       = errors.New("invalid or malformed token")
	ErrTokenExpired       = errors.New("token has expired")
	ErrRefreshTokenReused = errors.New("refresh token reuse detected")
	ErrSessionRevoked     = errors.New("session has been revoked")
	ErrServiceUnavailable = errors.New("authentication backend temporarily unavailable")
)

// UserClaims defines the JWT claims payload structure.
type UserClaims struct {
	UserID    uuid.UUID `json:"user_id"`
	SessionID uuid.UUID `json:"session_id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	jwt.RegisteredClaims
}

// TokenPair contains both access and refresh tokens.
type TokenPair struct {
	AccessToken  string
	RefreshToken string
}

// AuthService defines business operations for authentication and user accounts.
type AuthService interface {
	Register(ctx context.Context, email, password string) (*model.User, error)
	Login(ctx context.Context, email, password string) (*TokenPair, *model.User, error)
	ValidateToken(tokenString string) (*UserClaims, error)
	GetProfile(ctx context.Context, userID uuid.UUID) (*model.User, error)
	RefreshToken(ctx context.Context, refreshToken string) (*TokenPair, error)
	Logout(ctx context.Context, refreshToken string) error
}

// authService is the concrete implementation of AuthService.
type authService struct {
	userRepo     repository.UserRepository
	sessionRepo  repository.AuthSessionRepository
	publisher    queue.UserEventPublisher
	tx           repository.Transactor
	outboxRepo   repository.OutboxRepository
	jwtCfg       config.JWTConfig
	maxRotations int64
	now          func() time.Time
}

// NewAuthService constructs a new AuthService with user repository, JWT config, session store, and event/outbox dependencies.
func NewAuthService(
	userRepo repository.UserRepository,
	jwtCfg config.JWTConfig,
	sessionRepo repository.AuthSessionRepository,
	publisher queue.UserEventPublisher,
	tx repository.Transactor,
	outboxRepo repository.OutboxRepository,
) AuthService {
	return &authService{
		userRepo:     userRepo,
		sessionRepo:  sessionRepo,
		publisher:    publisher,
		tx:           tx,
		outboxRepo:   outboxRepo,
		jwtCfg:       jwtCfg,
		maxRotations: repository.DefaultMaxSessionRotations,
		now: func() time.Time {
			return time.Now().UTC()
		},
	}
}

// hashToken computes the lowercase hex SHA-256 digest of a high-entropy opaque token.
func hashToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}

// generateSecureRandomString creates a cryptographically secure 32-byte hex string.
func generateSecureRandomString() (string, error) {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}

// capExpiry returns now + ttl capped at maxExpiry so tokens never outlive their session family.
func capExpiry(now time.Time, ttl time.Duration, maxExpiry time.Time) time.Time {
	exp := now.Add(ttl)
	if exp.After(maxExpiry) {
		return maxExpiry
	}
	return exp
}

// Register hashes the user password, initializes default fields, and persists the user.
func (s *authService) Register(ctx context.Context, email, password string) (*model.User, error) {
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	if cleanEmail == "" {
		return nil, ErrInvalidEmail
	}

	if len(password) < 8 {
		return nil, ErrPasswordTooWeak
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("failed to hash password: %w", err)
	}

	user := &model.User{
		Email:        cleanEmail,
		PasswordHash: string(hashedPassword),
		Role:         "member",
	}

	if s.tx != nil && s.outboxRepo != nil {
		err = s.tx.WithinTx(ctx, func(txCtx context.Context) error {
			if err := s.userRepo.Create(txCtx, user); err != nil {
				return err
			}
			event := queue.NewUserEventFromContext(txCtx, queue.EventUserRegistered, user.ID, user.Email, user.Role)
			payload, err := json.Marshal(event)
			if err != nil {
				return fmt.Errorf("failed to marshal user outbox event: %w", err)
			}
			return s.outboxRepo.Enqueue(txCtx, &model.OutboxEvent{
				EventID:       event.EventID,
				AggregateType: "user",
				AggregateID:   user.ID,
				EventType:     string(event.EventType),
				Payload:       payload,
			})
		})
		if err != nil {
			return nil, err
		}
		return user, nil
	}

	if err := s.userRepo.Create(ctx, user); err != nil {
		return nil, err
	}

	if s.publisher != nil {
		event := queue.NewUserEventFromContext(ctx, queue.EventUserRegistered, user.ID, user.Email, user.Role)
		if err := s.publisher.PublishUserEvent(ctx, event); err != nil {
			log.Printf("QUEUE WARNING: failed to publish %s for user %s: %v\n", queue.EventUserRegistered, user.ID, err)
		}
	}

	return user, nil
}

// Login verifies credentials and creates an isolated session family with initial access and refresh tokens.
func (s *authService) Login(ctx context.Context, email, password string) (*TokenPair, *model.User, error) {
	cleanEmail := strings.ToLower(strings.TrimSpace(email))

	user, err := s.userRepo.GetByEmail(ctx, cleanEmail)
	if err != nil {
		if errors.Is(err, repository.ErrUserNotFound) {
			return nil, nil, ErrInvalidCredentials
		}
		return nil, nil, fmt.Errorf("%w: failed to lookup user: %v", ErrServiceUnavailable, err)
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return nil, nil, ErrInvalidCredentials
	}

	if s.sessionRepo == nil {
		return nil, nil, fmt.Errorf("%w: session store is not configured", ErrServiceUnavailable)
	}

	now := s.now().UTC()
	sessionID := uuid.New()
	sessionExpiresAt := now.Add(s.jwtCfg.SessionTTL)
	accessExpiresAt := capExpiry(now, s.jwtCfg.AccessTokenTTL, sessionExpiresAt)
	refreshExpiresAt := capExpiry(now, s.jwtCfg.RefreshTokenTTL, sessionExpiresAt)

	accessToken, err := s.generateAccessToken(user, sessionID, now, accessExpiresAt)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to generate access token: %w", err)
	}

	rawRefreshToken, err := generateSecureRandomString()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to generate refresh token: %w", err)
	}
	tokenHash := hashToken(rawRefreshToken)

	if err := s.sessionRepo.CreateSession(ctx, user.ID, sessionID, tokenHash, now, refreshExpiresAt, sessionExpiresAt); err != nil {
		if errors.Is(err, repository.ErrRedisUnavailable) {
			return nil, nil, fmt.Errorf("%w: %v", ErrServiceUnavailable, err)
		}
		return nil, nil, fmt.Errorf("failed to create auth session: %w", err)
	}

	return &TokenPair{
		AccessToken:  accessToken,
		RefreshToken: rawRefreshToken,
	}, user, nil
}

// RefreshToken atomically rotates a refresh token within its session family and detects token reuse.
// Clients are expected to serialize refresh calls per session; concurrent retries can trigger family revocation.
func (s *authService) RefreshToken(ctx context.Context, refreshToken string) (*TokenPair, error) {
	cleanToken := strings.TrimSpace(refreshToken)
	if cleanToken == "" {
		return nil, ErrInvalidToken
	}
	if s.sessionRepo == nil {
		return nil, fmt.Errorf("%w: session store is not configured", ErrServiceUnavailable)
	}

	now := s.now().UTC()
	nowUnix := now.Unix()
	oldHash := hashToken(cleanToken)

	// Read-only pre-check to retrieve session/user metadata before querying Postgres and minting candidates.
	// All state invariants are revalidated atomically inside the Redis Lua script before mutating.
	state, err := s.sessionRepo.GetRefreshSessionState(ctx, oldHash)
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrRedisUnavailable):
			return nil, fmt.Errorf("%w: %v", ErrServiceUnavailable, err)
		case errors.Is(err, repository.ErrAuthSessionNotFound), errors.Is(err, repository.ErrCorruptSessionState):
			return nil, ErrInvalidToken
		default:
			return nil, fmt.Errorf("failed to inspect refresh session: %w", err)
		}
	}

	if state.SessionStatus == "revoked" {
		return nil, ErrSessionRevoked
	}
	if state.SessionExpiresAt <= nowUnix {
		return nil, ErrTokenExpired
	}

	// Reject expired active tokens without triggering replay detection.
	if state.TokenStatus == "active" && state.TokenExpiresAt <= nowUnix {
		return nil, ErrTokenExpired
	}

	// If token is already marked used or mismatches current_token_hash, invoke atomic Lua path to revoke family.
	if state.TokenStatus == "used" || state.CurrentTokenHash != oldHash {
		candidateRaw, err := generateSecureRandomString()
		if err != nil {
			return nil, fmt.Errorf("failed to generate candidate token: %w", err)
		}
		_, rotErr := s.sessionRepo.RotateRefreshToken(ctx, repository.RotateRefreshTokenParams{
			OldTokenHash:    oldHash,
			NewTokenHash:    hashToken(candidateRaw),
			SessionID:       state.SessionID,
			ExpectedUserID:  state.UserID,
			Now:             now,
			RefreshTokenTTL: s.jwtCfg.RefreshTokenTTL,
			MaxRotations:    s.maxRotations,
		})
		return nil, s.mapRotationError(rotErr, state.UserID, state.SessionID)
	}

	// Verify user still exists and fetch latest role/email before mutating Redis state.
	user, err := s.userRepo.GetByID(ctx, state.UserID)
	if err != nil {
		if errors.Is(err, repository.ErrUserNotFound) {
			return nil, ErrInvalidToken
		}
		return nil, fmt.Errorf("%w: failed to load user: %v", ErrServiceUnavailable, err)
	}

	sessionExpiresAt := time.Unix(state.SessionExpiresAt, 0).UTC()
	accessExpiresAt := capExpiry(now, s.jwtCfg.AccessTokenTTL, sessionExpiresAt)
	if !accessExpiresAt.After(now) {
		return nil, ErrTokenExpired
	}

	newAccessToken, err := s.generateAccessToken(user, state.SessionID, now, accessExpiresAt)
	if err != nil {
		return nil, fmt.Errorf("failed to generate access token: %w", err)
	}

	newRawRefreshToken, err := generateSecureRandomString()
	if err != nil {
		return nil, fmt.Errorf("failed to generate refresh token: %w", err)
	}
	newHash := hashToken(newRawRefreshToken)

	_, err = s.sessionRepo.RotateRefreshToken(ctx, repository.RotateRefreshTokenParams{
		OldTokenHash:    oldHash,
		NewTokenHash:    newHash,
		SessionID:       state.SessionID,
		ExpectedUserID:  user.ID,
		Now:             now,
		RefreshTokenTTL: s.jwtCfg.RefreshTokenTTL,
		MaxRotations:    s.maxRotations,
	})
	if err != nil {
		return nil, s.mapRotationError(err, user.ID, state.SessionID)
	}

	return &TokenPair{
		AccessToken:  newAccessToken,
		RefreshToken: newRawRefreshToken,
	}, nil
}

func (s *authService) mapRotationError(err error, userID, sessionID uuid.UUID) error {
	switch {
	case errors.Is(err, repository.ErrRedisUnavailable):
		return fmt.Errorf("%w: %v", ErrServiceUnavailable, err)
	case errors.Is(err, repository.ErrAuthSessionNotFound):
		return ErrInvalidToken
	case errors.Is(err, repository.ErrAuthSessionExpired), errors.Is(err, repository.ErrRefreshTokenExpired):
		return ErrTokenExpired
	case errors.Is(err, repository.ErrAuthSessionRevoked):
		return ErrSessionRevoked
	case errors.Is(err, repository.ErrRefreshTokenReused):
		log.Printf("SECURITY WARNING: refresh token reuse detected; revoked session_id=%s user_id=%s\n", sessionID, userID)
		return ErrRefreshTokenReused
	case errors.Is(err, repository.ErrMaxSessionRotations):
		log.Printf("SECURITY WARNING: max refresh rotations reached; revoked session_id=%s user_id=%s\n", sessionID, userID)
		return ErrSessionRevoked
	case errors.Is(err, repository.ErrTokenConflict), errors.Is(err, repository.ErrCorruptSessionState):
		return fmt.Errorf("failed to rotate refresh token: %w", err)
	default:
		return fmt.Errorf("failed to rotate refresh token: %w", err)
	}
}

// Logout atomically revokes the session family associated with the provided refresh token.
func (s *authService) Logout(ctx context.Context, refreshToken string) error {
	cleanToken := strings.TrimSpace(refreshToken)
	if cleanToken == "" {
		return ErrInvalidToken
	}
	if s.sessionRepo == nil {
		return fmt.Errorf("%w: session store is not configured", ErrServiceUnavailable)
	}

	tokenHash := hashToken(cleanToken)
	res, err := s.sessionRepo.RevokeSessionByToken(ctx, tokenHash, s.now().UTC())
	if err != nil {
		if errors.Is(err, repository.ErrRedisUnavailable) {
			return fmt.Errorf("%w: %v", ErrServiceUnavailable, err)
		}
		return fmt.Errorf("failed to revoke session: %w", err)
	}

	if res != nil && res.Revoked {
		log.Printf("AUTH INFO: session_id=%s user_id=%s revoked via logout\n", res.SessionID, res.UserID)
	}

	return nil
}

// generateAccessToken creates a short-lived signed HS256 JWT access token bound to a session ID.
func (s *authService) generateAccessToken(user *model.User, sessionID uuid.UUID, issuedAt, expiresAt time.Time) (string, error) {
	claims := &UserClaims{
		UserID:    user.ID,
		SessionID: sessionID,
		Email:     user.Email,
		Role:      user.Role,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   user.ID.String(),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(issuedAt),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(s.jwtCfg.Secret))
}

// ValidateToken parses and verifies an HS256 JWT access token statelessly.
func (s *authService) ValidateToken(tokenString string) (*UserClaims, error) {
	token, err := jwt.ParseWithClaims(
		tokenString,
		&UserClaims{},
		func(token *jwt.Token) (interface{}, error) {
			if token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
				return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
			}
			return []byte(s.jwtCfg.Secret), nil
		},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
	)

	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return nil, ErrTokenExpired
		}
		return nil, ErrInvalidToken
	}

	claims, ok := token.Claims.(*UserClaims)
	if !ok || !token.Valid {
		return nil, ErrInvalidToken
	}
	if claims.UserID == uuid.Nil || claims.SessionID == uuid.Nil || strings.TrimSpace(claims.Email) == "" || strings.TrimSpace(claims.Role) == "" {
		return nil, ErrInvalidToken
	}

	return claims, nil
}

// GetProfile retrieves a user's details by their ID.
func (s *authService) GetProfile(ctx context.Context, userID uuid.UUID) (*model.User, error) {
	user, err := s.userRepo.GetByID(ctx, userID)
	if err != nil {
		if errors.Is(err, repository.ErrUserNotFound) {
			return nil, repository.ErrUserNotFound
		}
		return nil, fmt.Errorf("%w: failed to fetch user profile: %v", ErrServiceUnavailable, err)
	}
	return user, nil
}
