package good_stdlib_read

import (
	"context"
	"errors"
	"io"
)

func ErrorAfter(err error) { // want ErrorAfter:"mayShareParams param0:write"
	go func() { // want `shared memory .* written without channel transfer`
		_ = err.Error()
		_ = errors.Is(err, io.EOF)
	}()
}

func CtxAfter(ctx context.Context) { // want CtxAfter:"mayShareParams param0:read" CtxAfter:"writesParams none"
	go func() {
		<-ctx.Done()
	}()
}
