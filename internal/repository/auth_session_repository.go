package repository

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/blockaryan/taskflow/internal/infra"
)

const (
	// DefaultMaxSessionRotations bounds the number of refresh-token rotations within
	// a single 30-day session to prevent unbounded Redis key growth per family.
	DefaultMaxSessionRotations = 1000

	sessionKeyPrefix      = "auth:session:"
	refreshTokenKeyPrefix = "auth:rt:"
)

var (
	ErrAuthSessionNotFound = errors.New("auth session or refresh token not found")
	ErrAuthSessionExpired  = errors.New("auth session expired")
	ErrRefreshTokenExpired = errors.New("refresh token expired")
	ErrRefreshTokenReused  = errors.New("refresh token reuse detected")
	ErrAuthSessionRevoked  = errors.New("auth session revoked")
	ErrMaxSessionRotations = errors.New("maximum session rotations exceeded")
	ErrTokenConflict       = errors.New("replacement refresh token conflict")
	ErrCorruptSessionState = errors.New("corrupt auth session state")
	ErrRedisUnavailable    = errors.New("redis session store unavailable")
)

// RefreshSessionState represents a point-in-time snapshot of a refresh token and its session.
type RefreshSessionState struct {
	UserID           uuid.UUID
	SessionID        uuid.UUID
	TokenStatus      string
	TokenExpiresAt   int64
	SessionStatus    string
	SessionExpiresAt int64
	CurrentTokenHash string
	RotationCount    int64
}

// RotateRefreshTokenParams contains inputs required for atomic token rotation in Redis.
type RotateRefreshTokenParams struct {
	OldTokenHash    string
	NewTokenHash    string
	SessionID       uuid.UUID
	ExpectedUserID  uuid.UUID
	Now             time.Time
	RefreshTokenTTL time.Duration
	MaxRotations    int64
}

// RotateRefreshTokenResult contains metadata returned after a successful atomic rotation.
type RotateRefreshTokenResult struct {
	UserID                uuid.UUID
	SessionID             uuid.UUID
	RefreshTokenExpiresAt time.Time
	SessionExpiresAt      time.Time
}

// RevokeSessionResult contains metadata returned by atomic session revocation.
type RevokeSessionResult struct {
	UserID         uuid.UUID
	SessionID      uuid.UUID
	Revoked        bool
	AlreadyRevoked bool
	NotFound       bool
}

// AuthSessionRepository defines stateful session and refresh-token persistence operations.
type AuthSessionRepository interface {
	CreateSession(ctx context.Context, userID, sessionID uuid.UUID, tokenHash string, now, rtExpiresAt, sessionExpiresAt time.Time) error
	GetRefreshSessionState(ctx context.Context, tokenHash string) (*RefreshSessionState, error)
	RotateRefreshToken(ctx context.Context, params RotateRefreshTokenParams) (*RotateRefreshTokenResult, error)
	RevokeSessionByToken(ctx context.Context, tokenHash string, now time.Time) (*RevokeSessionResult, error)
}

// RedisAuthSessionRepository implements AuthSessionRepository using Redis hashes and Lua scripts.
type RedisAuthSessionRepository struct {
	redis *infra.RedisClient
}

// NewRedisAuthSessionRepository constructs a Redis-backed AuthSessionRepository.
func NewRedisAuthSessionRepository(redisClient *infra.RedisClient) *RedisAuthSessionRepository {
	return &RedisAuthSessionRepository{redis: redisClient}
}

// SessionKey returns the Redis key for a session family hash.
func SessionKey(sessionID uuid.UUID) string {
	return sessionKeyPrefix + sessionID.String()
}

// RefreshTokenKey returns the Redis key for a hashed refresh token record.
func RefreshTokenKey(tokenHash string) string {
	return refreshTokenKeyPrefix + tokenHash
}

// createSessionScript atomically creates both the session hash and initial refresh-token hash.
// All arguments and key non-existence are validated prior to any Redis mutations.
var createSessionScript = redis.NewScript(`
local userID = ARGV[1]
local sessionID = ARGV[2]
local tokenHash = ARGV[3]
local now = tonumber(ARGV[4])
local rtExp = tonumber(ARGV[5])
local sessExp = tonumber(ARGV[6])

if not userID or userID == "" or not sessionID or sessionID == "" or not tokenHash or tokenHash == "" then
	return {"INVALID_ARGS"}
end
if not now or now <= 0 or not rtExp or rtExp <= now or not sessExp or sessExp < rtExp then
	return {"INVALID_ARGS"}
end

if redis.call("EXISTS", KEYS[1]) ~= 0 or redis.call("EXISTS", KEYS[2]) ~= 0 then
	return {"CONFLICT"}
end

redis.call("HSET", KEYS[1],
	"user_id", userID,
	"status", "active",
	"current_token_hash", tokenHash,
	"created_at", tostring(now),
	"expires_at", tostring(sessExp),
	"rotation_count", "0"
)
redis.call("EXPIREAT", KEYS[1], sessExp)

redis.call("HSET", KEYS[2],
	"user_id", userID,
	"session_id", sessionID,
	"status", "active",
	"expires_at", tostring(rtExp)
)
redis.call("EXPIREAT", KEYS[2], sessExp)

return {"OK"}
`)

// rotateRefreshTokenScript atomically validates the token family and rotates the refresh token.
// All state validations execute before any mutations. Consumed tokens are retained with status="used"
// and EXPIREAT equal to the absolute session expiration to allow replay detection across the session.
var rotateRefreshTokenScript = redis.NewScript(`
local oldHash = ARGV[1]
local newHash = ARGV[2]
local now = tonumber(ARGV[3])
local refreshTTL = tonumber(ARGV[4])
local maxRotations = tonumber(ARGV[5])
local expectedUserID = ARGV[6]

if not oldHash or oldHash == "" or not newHash or newHash == "" or oldHash == newHash then
	return {"INVALID_ARGS"}
end
if not now or now <= 0 or not refreshTTL or refreshTTL <= 0 or not maxRotations or maxRotations <= 0 then
	return {"INVALID_ARGS"}
end
if not expectedUserID or expectedUserID == "" then
	return {"INVALID_ARGS"}
end

local rtType = redis.call("TYPE", KEYS[1]).ok
if rtType == "none" then
	return {"NOT_FOUND"}
end
if rtType ~= "hash" then
	return {"CORRUPT_STATE"}
end

if redis.call("EXISTS", KEYS[2]) ~= 0 then
	return {"CONFLICT"}
end

local sessType = redis.call("TYPE", KEYS[3]).ok
if sessType == "none" then
	return {"NOT_FOUND"}
end
if sessType ~= "hash" then
	return {"CORRUPT_STATE"}
end

local rtFields = redis.call("HMGET", KEYS[1], "user_id", "session_id", "status", "expires_at")
local rtUserID = rtFields[1]
local rtSessionID = rtFields[2]
local rtStatus = rtFields[3]
local rtExp = tonumber(rtFields[4])

if not rtUserID or rtUserID == "" or not rtSessionID or rtSessionID == "" then
	return {"CORRUPT_STATE"}
end
if rtStatus ~= "active" and rtStatus ~= "used" then
	return {"CORRUPT_STATE"}
end
if not rtExp or rtExp <= 0 then
	return {"CORRUPT_STATE"}
end
if KEYS[3] ~= ("auth:session:" .. rtSessionID) then
	return {"CORRUPT_STATE"}
end

local sessFields = redis.call("HMGET", KEYS[3], "user_id", "status", "current_token_hash", "expires_at", "rotation_count")
local sessUserID = sessFields[1]
local sessStatus = sessFields[2]
local sessCurrentHash = sessFields[3]
local sessExp = tonumber(sessFields[4])
local rotCount = tonumber(sessFields[5])

if not sessUserID or sessUserID == "" or not sessCurrentHash or sessCurrentHash == "" then
	return {"CORRUPT_STATE"}
end
if sessStatus ~= "active" and sessStatus ~= "revoked" then
	return {"CORRUPT_STATE"}
end
if not sessExp or sessExp <= 0 or not rotCount or rotCount < 0 then
	return {"CORRUPT_STATE"}
end
if sessUserID ~= rtUserID or rtUserID ~= expectedUserID then
	return {"USER_MISMATCH"}
end

if sessStatus == "revoked" then
	return {"SESSION_REVOKED", sessUserID, rtSessionID}
end
if sessExp <= now then
	return {"SESSION_EXPIRED", sessUserID, rtSessionID}
end

-- Check used/replayed token before active expiration; expired active tokens must not revoke the session.
if rtStatus == "used" then
	redis.call("HSET", KEYS[3], "status", "revoked")
	redis.call("EXPIREAT", KEYS[3], sessExp)
	return {"REUSED", sessUserID, rtSessionID}
end

if rtExp <= now then
	return {"TOKEN_EXPIRED", sessUserID, rtSessionID}
end

if sessCurrentHash ~= oldHash then
	redis.call("HSET", KEYS[3], "status", "revoked")
	redis.call("EXPIREAT", KEYS[3], sessExp)
	return {"REUSED", sessUserID, rtSessionID}
end

if rotCount >= maxRotations then
	redis.call("HSET", KEYS[3], "status", "revoked")
	redis.call("EXPIREAT", KEYS[3], sessExp)
	return {"MAX_ROTATIONS", sessUserID, rtSessionID}
end

local newRTExp = math.min(now + refreshTTL, sessExp)
if newRTExp <= now then
	return {"SESSION_EXPIRED", sessUserID, rtSessionID}
end

redis.call("HSET", KEYS[1], "status", "used")
redis.call("EXPIREAT", KEYS[1], sessExp)

redis.call("HSET", KEYS[2],
	"user_id", sessUserID,
	"session_id", rtSessionID,
	"status", "active",
	"expires_at", tostring(newRTExp)
)
redis.call("EXPIREAT", KEYS[2], sessExp)

redis.call("HSET", KEYS[3],
	"current_token_hash", newHash,
	"rotation_count", tostring(rotCount + 1)
)
redis.call("EXPIREAT", KEYS[3], sessExp)

return {"OK", sessUserID, rtSessionID, tostring(newRTExp), tostring(sessExp)}
`)

// revokeSessionByTokenScript atomically revokes a token family without recreating expired keys.
var revokeSessionByTokenScript = redis.NewScript(`
local now = tonumber(ARGV[1])
if not now or now <= 0 then
	return {"INVALID_ARGS"}
end

local rtType = redis.call("TYPE", KEYS[1]).ok
if rtType == "none" then
	return {"NOT_FOUND"}
end
if rtType ~= "hash" then
	return {"CORRUPT_STATE"}
end

local rtFields = redis.call("HMGET", KEYS[1], "user_id", "session_id")
local rtUserID = rtFields[1]
local rtSessionID = rtFields[2]
if not rtUserID or rtUserID == "" or not rtSessionID or rtSessionID == "" then
	return {"CORRUPT_STATE"}
end

local sessionKey = "auth:session:" .. rtSessionID
local sessType = redis.call("TYPE", sessionKey).ok
if sessType == "none" then
	return {"SESSION_MISSING"}
end
if sessType ~= "hash" then
	return {"CORRUPT_STATE"}
end

local sessFields = redis.call("HMGET", sessionKey, "status", "expires_at")
local sessStatus = sessFields[1]
local sessExp = tonumber(sessFields[2])
if (sessStatus ~= "active" and sessStatus ~= "revoked") or not sessExp or sessExp <= 0 then
	return {"CORRUPT_STATE"}
end

if sessExp <= now then
	return {"SESSION_EXPIRED"}
end

if sessStatus == "revoked" then
	return {"ALREADY_REVOKED", rtUserID, rtSessionID}
end

redis.call("HSET", sessionKey, "status", "revoked")
redis.call("EXPIREAT", sessionKey, sessExp)

return {"REVOKED", rtUserID, rtSessionID}
`)

func (r *RedisAuthSessionRepository) client() (*redis.Client, error) {
	if r == nil || r.redis == nil || r.redis.Client == nil {
		return nil, ErrRedisUnavailable
	}
	return r.redis.Client, nil
}

// CreateSession atomically stores the session family and initial active refresh token.
func (r *RedisAuthSessionRepository) CreateSession(
	ctx context.Context,
	userID, sessionID uuid.UUID,
	tokenHash string,
	now, rtExpiresAt, sessionExpiresAt time.Time,
) error {
	rdb, err := r.client()
	if err != nil {
		return err
	}

	res, err := createSessionScript.Run(
		ctx,
		rdb,
		[]string{SessionKey(sessionID), RefreshTokenKey(tokenHash)},
		userID.String(),
		sessionID.String(),
		tokenHash,
		now.Unix(),
		rtExpiresAt.Unix(),
		sessionExpiresAt.Unix(),
	).StringSlice()
	if err != nil {
		return fmt.Errorf("%w: create session script failed: %v", ErrRedisUnavailable, err)
	}
	if len(res) == 0 {
		return ErrCorruptSessionState
	}

	switch res[0] {
	case "OK":
		return nil
	case "CONFLICT":
		return ErrTokenConflict
	default:
		return fmt.Errorf("%w: unexpected create session status %q", ErrCorruptSessionState, res[0])
	}
}

// GetRefreshSessionState performs a read-only inspection of the refresh token and its session.
func (r *RedisAuthSessionRepository) GetRefreshSessionState(ctx context.Context, tokenHash string) (*RefreshSessionState, error) {
	rdb, err := r.client()
	if err != nil {
		return nil, err
	}

	rtKey := RefreshTokenKey(tokenHash)
	rtMap, err := rdb.HGetAll(ctx, rtKey).Result()
	if err != nil {
		return nil, fmt.Errorf("%w: failed to read refresh token: %v", ErrRedisUnavailable, err)
	}
	if len(rtMap) == 0 {
		return nil, ErrAuthSessionNotFound
	}

	userID, err := uuid.Parse(rtMap["user_id"])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid refresh token user_id", ErrCorruptSessionState)
	}
	sessionID, err := uuid.Parse(rtMap["session_id"])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid refresh token session_id", ErrCorruptSessionState)
	}
	rtExp, err := strconv.ParseInt(rtMap["expires_at"], 10, 64)
	if err != nil || rtExp <= 0 {
		return nil, fmt.Errorf("%w: invalid refresh token expires_at", ErrCorruptSessionState)
	}
	rtStatus := rtMap["status"]
	if rtStatus != "active" && rtStatus != "used" {
		return nil, fmt.Errorf("%w: invalid refresh token status", ErrCorruptSessionState)
	}

	sessMap, err := rdb.HGetAll(ctx, SessionKey(sessionID)).Result()
	if err != nil {
		return nil, fmt.Errorf("%w: failed to read auth session: %v", ErrRedisUnavailable, err)
	}
	if len(sessMap) == 0 {
		return nil, ErrAuthSessionNotFound
	}

	sessUserID, err := uuid.Parse(sessMap["user_id"])
	if err != nil || sessUserID != userID {
		return nil, fmt.Errorf("%w: session user_id mismatch", ErrCorruptSessionState)
	}
	sessExp, err := strconv.ParseInt(sessMap["expires_at"], 10, 64)
	if err != nil || sessExp <= 0 {
		return nil, fmt.Errorf("%w: invalid session expires_at", ErrCorruptSessionState)
	}
	rotCount, err := strconv.ParseInt(sessMap["rotation_count"], 10, 64)
	if err != nil || rotCount < 0 {
		return nil, fmt.Errorf("%w: invalid session rotation_count", ErrCorruptSessionState)
	}
	sessStatus := sessMap["status"]
	if sessStatus != "active" && sessStatus != "revoked" {
		return nil, fmt.Errorf("%w: invalid session status", ErrCorruptSessionState)
	}

	return &RefreshSessionState{
		UserID:           userID,
		SessionID:        sessionID,
		TokenStatus:      rtStatus,
		TokenExpiresAt:   rtExp,
		SessionStatus:    sessStatus,
		SessionExpiresAt: sessExp,
		CurrentTokenHash: sessMap["current_token_hash"],
		RotationCount:    rotCount,
	}, nil
}

// RotateRefreshToken atomically validates and rotates a refresh token within its session family.
func (r *RedisAuthSessionRepository) RotateRefreshToken(ctx context.Context, params RotateRefreshTokenParams) (*RotateRefreshTokenResult, error) {
	rdb, err := r.client()
	if err != nil {
		return nil, err
	}

	maxRotations := params.MaxRotations
	if maxRotations <= 0 {
		maxRotations = DefaultMaxSessionRotations
	}

	refreshTTLSec := int64(params.RefreshTokenTTL.Seconds())
	if refreshTTLSec <= 0 {
		return nil, fmt.Errorf("%w: invalid refresh token ttl", ErrCorruptSessionState)
	}

	res, err := rotateRefreshTokenScript.Run(
		ctx,
		rdb,
		[]string{
			RefreshTokenKey(params.OldTokenHash),
			RefreshTokenKey(params.NewTokenHash),
			SessionKey(params.SessionID),
		},
		params.OldTokenHash,
		params.NewTokenHash,
		params.Now.Unix(),
		refreshTTLSec,
		maxRotations,
		params.ExpectedUserID.String(),
	).StringSlice()
	if err != nil {
		return nil, fmt.Errorf("%w: rotate refresh token script failed: %v", ErrRedisUnavailable, err)
	}
	if len(res) == 0 {
		return nil, ErrCorruptSessionState
	}

	switch res[0] {
	case "OK":
		if len(res) < 5 {
			return nil, ErrCorruptSessionState
		}
		uid, err := uuid.Parse(res[1])
		if err != nil {
			return nil, ErrCorruptSessionState
		}
		sid, err := uuid.Parse(res[2])
		if err != nil {
			return nil, ErrCorruptSessionState
		}
		rtExp, err := strconv.ParseInt(res[3], 10, 64)
		if err != nil {
			return nil, ErrCorruptSessionState
		}
		sessExp, err := strconv.ParseInt(res[4], 10, 64)
		if err != nil {
			return nil, ErrCorruptSessionState
		}
		return &RotateRefreshTokenResult{
			UserID:                uid,
			SessionID:             sid,
			RefreshTokenExpiresAt: time.Unix(rtExp, 0).UTC(),
			SessionExpiresAt:      time.Unix(sessExp, 0).UTC(),
		}, nil
	case "NOT_FOUND":
		return nil, ErrAuthSessionNotFound
	case "SESSION_REVOKED":
		return nil, ErrAuthSessionRevoked
	case "SESSION_EXPIRED":
		return nil, ErrAuthSessionExpired
	case "TOKEN_EXPIRED":
		return nil, ErrRefreshTokenExpired
	case "REUSED":
		return nil, ErrRefreshTokenReused
	case "MAX_ROTATIONS":
		return nil, ErrMaxSessionRotations
	case "CONFLICT":
		return nil, ErrTokenConflict
	case "USER_MISMATCH", "CORRUPT_STATE", "INVALID_ARGS":
		return nil, fmt.Errorf("%w: %s", ErrCorruptSessionState, res[0])
	default:
		return nil, fmt.Errorf("%w: unexpected status %q", ErrCorruptSessionState, res[0])
	}
}

// RevokeSessionByToken atomically revokes the session associated with the given refresh-token hash.
func (r *RedisAuthSessionRepository) RevokeSessionByToken(ctx context.Context, tokenHash string, now time.Time) (*RevokeSessionResult, error) {
	rdb, err := r.client()
	if err != nil {
		return nil, err
	}

	res, err := revokeSessionByTokenScript.Run(
		ctx,
		rdb,
		[]string{RefreshTokenKey(tokenHash)},
		now.Unix(),
	).StringSlice()
	if err != nil {
		return nil, fmt.Errorf("%w: revoke session script failed: %v", ErrRedisUnavailable, err)
	}
	if len(res) == 0 {
		return nil, ErrCorruptSessionState
	}

	switch res[0] {
	case "REVOKED":
		uid, _ := uuid.Parse(res[1])
		sid, _ := uuid.Parse(res[2])
		return &RevokeSessionResult{
			UserID:    uid,
			SessionID: sid,
			Revoked:   true,
		}, nil
	case "ALREADY_REVOKED":
		uid, _ := uuid.Parse(res[1])
		sid, _ := uuid.Parse(res[2])
		return &RevokeSessionResult{
			UserID:         uid,
			SessionID:      sid,
			AlreadyRevoked: true,
		}, nil
	case "NOT_FOUND", "SESSION_MISSING", "SESSION_EXPIRED":
		return &RevokeSessionResult{NotFound: true}, nil
	default:
		return nil, fmt.Errorf("%w: unexpected revoke status %q", ErrCorruptSessionState, res[0])
	}
}
