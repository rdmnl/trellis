package payments

import (
	_ "embed"
	_ "net/http/pprof"
	"log/slog"
)

func quiet() { slog.SetLogLoggerLevel(slog.LevelError) }
