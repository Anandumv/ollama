package logutil

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const LevelTrace slog.Level = -8

// NewLogger shortens home directory paths in messages and attributes.
func NewLogger(w io.Writer, level slog.Level) *slog.Logger {
	home, err := os.UserHomeDir()
	home = filepath.Clean(home)
	hideHome := err == nil && filepath.Dir(home) != home
	sep := string(filepath.Separator)

	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{
		Level:     level,
		AddSource: true,
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			if attr.Key == slog.LevelKey && attr.Value.Any() == LevelTrace {
				attr.Value = slog.StringValue("TRACE")
			}
			if source, ok := attr.Value.Any().(*slog.Source); ok && attr.Key == slog.SourceKey {
				source.File = filepath.Base(source.File)
			}
			if hideHome && (attr.Value.Kind() == slog.KindString || attr.Value.Kind() == slog.KindAny) {
				var s string
				switch v := attr.Value.Any().(type) {
				case string:
					s = v
				case []byte:
					s = string(v)
				default:
					s = fmt.Sprintf("%+v", v)
				}
				short := strings.ReplaceAll(s, home+sep, "~"+sep)
				if prefix, ok := strings.CutSuffix(short, home); ok {
					short = prefix + "~"
				}
				if short != s {
					attr.Value = slog.StringValue(short)
				}
			}
			return attr
		},
	}))
}

type key string

func Trace(msg string, args ...any) {
	TraceContext(context.WithValue(context.TODO(), key("skip"), 1), msg, args...)
}

func TraceContext(ctx context.Context, msg string, args ...any) {
	if logger := slog.Default(); logger.Enabled(ctx, LevelTrace) {
		skip, _ := ctx.Value(key("skip")).(int)
		pc, _, _, _ := runtime.Caller(1 + skip)
		record := slog.NewRecord(time.Now(), LevelTrace, msg, pc)
		record.Add(args...)
		logger.Handler().Handle(ctx, record)
	}
}
