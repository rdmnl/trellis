package app

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"text/template"
	"time"
)

func Noisy(l *slog.Logger) {
	fmt.Println("hi")
	println("raw")
	slog.Info("global")
	l.Info("given logger is fine")
	_, _ = filepath.Abs(".")
	_, _ = time.LoadLocation("UTC")
	_, _ = template.New("t").ParseFiles("a.tmpl")
	_ = fmt.Sprintf("%d", 1)
}
