package blitzplugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Errorf returns an error with a gRPC status code, for when neither ConfigErrorf
// nor RetryableErrorf fits. The format is that of fmt.Errorf.
//
// Blitz shows the message of every error to the user, so keep secrets out of it.
// An error without a code from this package has the code Internal, also when it is
// a gRPC error from another service.
func Errorf(code codes.Code, format string, args ...any) error {
	if code == codes.OK {
		code = codes.Internal // OK would hide the error.
	}
	return &codedError{error: fmt.Errorf(format, args...), code: code}
}

type codedError struct {
	error
	code codes.Code
}

func (e *codedError) Unwrap() error { return e.error }

// toStatus returns the gRPC error for an error of the plugin.
func toStatus(ctx context.Context, err error) error {
	var coded *codedError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &coded):
		return status.Error(coded.code, err.Error())
	case ctx.Err() != nil: // Then the error is most likely a result of that.
		return status.FromContextError(ctx.Err()).Err()
	}
	return status.Error(codes.Internal, err.Error())
}

// guard runs code of the plugin, and turns a panic into an error.
func guard(run func() error) (err error) {
	defer func() {
		if cause := recover(); cause != nil {
			slog.Error("the plugin panicked", "panic", fmt.Sprint(cause), "stack", string(debug.Stack()))
			err = fmt.Errorf("panic: %v", cause)
		}
	}()
	return run()
}

// ConfigErrorf returns the error for a wrong configuration. Say what the user has
// to change.
func ConfigErrorf(format string, args ...any) error {
	return Errorf(codes.InvalidArgument, format, args...)
}

// RetryableErrorf returns the error for something that did not work this time.
// Only after this one may Blitz send a batch again, so records may arrive twice.
func RetryableErrorf(format string, args ...any) error {
	return Errorf(codes.Unavailable, format, args...)
}
