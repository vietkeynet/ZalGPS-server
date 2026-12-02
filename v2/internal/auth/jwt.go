// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"math/big"
	"strconv"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	josejson "github.com/go-jose/go-jose/v4/json"
)

const maxAccessTokenBytes = 16 << 10
const maxClaimsBytes = 8 << 10
const maxClaimsFields = 32
const minRSABits = 2048
const maxRSABits = 4096
const maxTrustedKeys = 16
const maxIdentityBytes = 256
const maxAudienceCount = 16

// Bound the pilot to dates through year 9999, avoiding time.Time overflow.
const maxNumericDateSeconds = 253402300799

var errInvalidAccessToken = errors.New("invalid access token")

type JWTConfig struct {
	Issuer      string
	Audience    string
	Keys        map[string]*rsa.PublicKey
	MaxLifetime time.Duration
	MaxAge      time.Duration
	Now         func() time.Time
}

type JWTVerifier struct {
	issuer, audience    string
	keys                map[string]*rsa.PublicKey
	maxLifetime, maxAge time.Duration
	now                 func() time.Time
}
type accessClaims struct {
	Issuer   string
	Subject  string
	Audience josejson.RawMessage
	Session  string
}

// NewJWTVerifier accepts a restricted at+jwt access-token profile, RS256 compact JWS only,
// exact issuer/audience, and explicitly configured static RSA keys.
func NewJWTVerifier(c JWTConfig) (*JWTVerifier, error) {
	if !validIdentity(c.Issuer) || !validIdentity(c.Audience) || c.MaxLifetime <= 0 || c.MaxLifetime > 365*24*time.Hour || c.MaxAge <= 0 || c.MaxAge > 365*24*time.Hour || len(c.Keys) == 0 || len(c.Keys) > maxTrustedKeys {
		return nil, errInvalidAccessToken
	}
	keys := make(map[string]*rsa.PublicKey, len(c.Keys))
	for kid, k := range c.Keys {
		if !validIdentity(kid) || k == nil || k.N == nil || k.N.Sign() <= 0 || k.N.Bit(0) == 0 || k.N.BitLen() < minRSABits || k.N.BitLen() > maxRSABits || k.E < 3 || k.E > 1<<31-1 || k.E%2 == 0 {
			return nil, errInvalidAccessToken
		}
		keys[kid] = &rsa.PublicKey{N: new(big.Int).Set(k.N), E: k.E}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return &JWTVerifier{c.Issuer, c.Audience, keys, c.MaxLifetime, c.MaxAge, c.Now}, nil
}

func validIdentity(s string) bool {
	if len(s) == 0 || len(s) > maxIdentityBytes || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == 0xfffd {
			return false
		}
	}
	return true
}

func (v *JWTVerifier) VerifyToken(ctx context.Context, raw string) (UntrustedClaims, error) {
	deny := func() (UntrustedClaims, error) { return UntrustedClaims{}, errInvalidAccessToken }
	if v == nil || ctx == nil || ctx.Err() != nil || raw == "" || len(raw) > maxAccessTokenBytes || strings.Count(raw, ".") != 2 {
		return deny()
	}
	protected, err := base64.RawURLEncoding.DecodeString(strings.Split(raw, ".")[0])
	if err != nil || !validProtectedHeader(protected) {
		return deny()
	}
	s, err := jose.ParseSignedCompact(raw, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil || len(s.Signatures) != 1 {
		return deny()
	}
	h := s.Signatures[0].Protected
	if h.Algorithm != string(jose.RS256) || h.KeyID == "" || h.JSONWebKey != nil || h.ExtraHeaders[jose.HeaderKey("jku")] != nil || h.ExtraHeaders[jose.HeaderKey("x5u")] != nil || h.ExtraHeaders[jose.HeaderKey("cty")] != nil || h.ExtraHeaders[jose.HeaderKey("zip")] != nil {
		return deny()
	}
	if typ, ok := h.ExtraHeaders[jose.HeaderKey("typ")].(string); !ok || typ != "at+jwt" {
		return deny()
	}
	key, ok := v.keys[h.KeyID]
	if !ok {
		return deny()
	}
	payload, err := s.Verify(key)
	if err != nil || ctx.Err() != nil || len(payload) > maxClaimsBytes {
		return deny()
	}
	var fields map[string]josejson.RawMessage
	if err := josejson.Unmarshal(payload, &fields); err != nil || len(fields) > maxClaimsFields {
		return deny()
	}
	var c accessClaims
	if err := josejson.Unmarshal(fields["iss"], &c.Issuer); err != nil {
		return deny()
	}
	if err := josejson.Unmarshal(fields["sub"], &c.Subject); err != nil {
		return deny()
	}
	if err := josejson.Unmarshal(fields["sid"], &c.Session); err != nil {
		return deny()
	}
	c.Audience = fields["aud"]
	for key := range fields {
		for _, exact := range []string{"iss", "sub", "aud", "exp", "nbf", "iat", "sid"} {
			if strings.EqualFold(key, exact) && key != exact {
				return deny()
			}
		}
	}
	if ctx.Err() != nil || c.Issuer != v.issuer || !validIdentity(c.Subject) || !validIdentity(c.Session) || !audienceMatches(c.Audience, v.audience) {
		return deny()
	}
	exp, okExp := numericDateRaw(fields["exp"])
	nbf, okNbf := numericDateRaw(fields["nbf"])
	iat, okIat := numericDateRaw(fields["iat"])
	now := v.now()
	if !okExp || !okNbf || !okIat || !exp.After(now) || nbf.After(now) || iat.After(now) || iat.After(nbf) || nbf.After(exp) || exp.Sub(iat) > v.maxLifetime || now.Sub(iat) > v.maxAge {
		return deny()
	}
	if ctx.Err() != nil {
		return deny()
	}
	return UntrustedClaims{Issuer: c.Issuer, Audience: []string{v.audience}, Subject: c.Subject, Session: c.Session, Expires: exp}, nil
}

func validProtectedHeader(raw []byte) bool {
	var fields map[string]josejson.RawMessage
	if len(raw) == 0 || len(raw) > 1024 || josejson.Unmarshal(raw, &fields) != nil || len(fields) != 3 {
		return false
	}
	for key := range fields {
		if key != "alg" && key != "kid" && key != "typ" {
			return false
		}
	}
	return fields["alg"] != nil && fields["kid"] != nil && fields["typ"] != nil
}

func audienceMatches(raw josejson.RawMessage, want string) bool {
	var one string
	if err := josejson.Unmarshal(raw, &one); err == nil {
		return validIdentity(one) && one == want
	}
	var many []josejson.RawMessage
	if err := josejson.Unmarshal(raw, &many); err != nil || len(many) == 0 || len(many) > maxAudienceCount {
		return false
	}
	matched := false
	for _, item := range many {
		var value string
		if len(item) == 0 || item[0] != '"' || josejson.Unmarshal(item, &value) != nil || !validIdentity(value) {
			return false
		}
		matched = matched || value == want
	}
	return matched
}
func numericDateRaw(raw []byte) (time.Time, bool) {
	if len(raw) == 0 {
		return time.Time{}, false
	}
	i := 0
	for i < len(raw) && (raw[i] == ' ' || raw[i] == '\n' || raw[i] == '\r' || raw[i] == '\t') {
		i++
	}
	if i == len(raw) || (raw[i] != '-' && (raw[i] < '0' || raw[i] > '9')) {
		return time.Time{}, false
	}
	return numericDateToken(string(raw[i:]))
}

func numericDateToken(s string) (time.Time, bool) {
	if len(s) == 0 || len(s) > 128 {
		return time.Time{}, false
	}
	if s[0] == '-' {
		return time.Time{}, false
	}
	i := 0
	if s[i] == '0' {
		i++
		if i < len(s) && s[i] >= '0' && s[i] <= '9' {
			return time.Time{}, false
		}
	} else if s[i] >= '1' && s[i] <= '9' {
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	} else {
		return time.Time{}, false
	}
	fracDigits := 0
	if i < len(s) && s[i] == '.' {
		i++
		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		fracDigits = i - start
		if fracDigits == 0 {
			return time.Time{}, false
		}
	}
	exponent := 0
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		sign := 1
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			if s[i] == '-' {
				sign = -1
			}
			i++
		}
		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if start == i || i-start > 4 {
			return time.Time{}, false
		}
		e, err := strconv.Atoi(s[start:i])
		if err != nil || e > 1000 {
			return time.Time{}, false
		}
		exponent = sign * e
	}
	if i != len(s) || fracDigits > 128 {
		return time.Time{}, false
	}
	digits := strings.Replace(s[:i], ".", "", 1)
	if j := strings.IndexAny(digits, "eE"); j >= 0 {
		digits = digits[:j]
	}
	decimalScale := fracDigits - exponent
	if decimalScale < -1000 || decimalScale > 1000 {
		return time.Time{}, false
	}
	numerator, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return time.Time{}, false
	}
	denominator := big.NewInt(1)
	if decimalScale > 0 {
		denominator.Exp(big.NewInt(10), big.NewInt(int64(decimalScale)), nil)
	} else if decimalScale < 0 {
		numerator.Mul(numerator, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-decimalScale)), nil))
	}
	whole := new(big.Int).Quo(numerator, denominator)
	if !whole.IsInt64() || whole.Int64() > maxNumericDateSeconds {
		return time.Time{}, false
	}
	remainder := new(big.Int).Rem(numerator, denominator)
	scaledRemainder := new(big.Int).Mul(remainder, big.NewInt(int64(time.Second)))
	nanos, subNanosecond := new(big.Int).QuoRem(scaledRemainder, denominator, new(big.Int))
	if subNanosecond.Sign() != 0 {
		return time.Time{}, false
	}
	return time.Unix(whole.Int64(), nanos.Int64()), true
}
