package root

import "log/slog"

func install() { slog.SetDefault(slog.Default()) }
