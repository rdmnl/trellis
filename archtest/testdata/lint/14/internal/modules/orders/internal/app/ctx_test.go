package app

import (
	"context"
	"testing"
)

func helper(t *testing.T, ctx context.Context) { t.Helper(); _ = ctx }

func TestRestart(t *testing.T) { helper(t, t.Context()) }
