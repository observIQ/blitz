package control

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"os"
	"strings"

	"go.uber.org/zap"

	"github.com/observiq/blitz/internal/config"
)

// minToken is the length of the shortest token that is accepted.
const minToken = 16

// readToken returns the token for HTTP and HTTPS from the file of cfg, or without one
// from the environment. Its errors never have the token.
func readToken(cfg config.Control, logger *zap.Logger) (string, error) {
	token, from := os.Getenv(config.ControlTokenEnv), config.ControlTokenEnv
	if cfg.TokenFile != "" {
		b, err := os.ReadFile(cfg.TokenFile) // #nosec G304 -- the user names the file
		if err != nil {
			return "", fmt.Errorf("read control.tokenFile: %w", err)
		}
		token, from = string(b), cfg.TokenFile
		if readableByAll(cfg.TokenFile) {
			logger.Warn("Every user of this machine can read the token of the controller", zap.String("tokenFile", cfg.TokenFile))
		}
	}
	token = strings.TrimSpace(token)
	if token == "" {
		if cfg.TokenFile != "" {
			return "", fmt.Errorf("the token file %s is empty", from)
		}
		return "", errors.New("control.transport http and https need a token, from the file control.tokenFile or the environment variable " + config.ControlTokenEnv)
	}
	if len(token) < minToken {
		return "", fmt.Errorf("the token of %s must have at least %d characters", from, minToken)
	}
	for _, r := range token {
		if r <= ' ' || r > '~' {
			return "", fmt.Errorf("the token of %s can only have visible ASCII characters", from)
		}
	}
	return token, nil
}

// tokenCheck compares tokens in constant time. It has only the hash of the right one, so
// that the time does not depend on the length either.
type tokenCheck [sha256.Size]byte

func newTokenCheck(token string) tokenCheck { return sha256.Sum256([]byte(token)) }

func (c tokenCheck) matches(token string) bool {
	sum := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(c[:], sum[:]) == 1
}
