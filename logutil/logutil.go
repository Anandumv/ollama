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

// NewLogger returns a text logger that writes the home folder as ~. Trace lines
// are left as they are.
func NewLogger(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(homeHandler{slog.NewTextHandler(w, &slog.HandlerOptions{
		Level:     level,
		AddSource: true,
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			switch attr.Key {
			case slog.LevelKey:
				switch attr.Value.Any().(slog.Level) {
				case LevelTrace:
					attr.Value = slog.StringValue("TRACE")
				}
			case slog.SourceKey:
				if source, ok := attr.Value.Any().(*slog.Source); ok {
					source.File = filepath.Base(source.File)
				}
			}
			return attr
		},
	})})
}

type homeHandler struct{ slog.Handler }

func (h homeHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level < slog.LevelDebug {
		return h.Handler.Handle(ctx, r)
	}

	short := slog.NewRecord(r.Time, r.Level, shortenHome(r.Message), r.PC)
	r.Attrs(func(attr slog.Attr) bool {
		short.AddAttrs(shortenAttr(attr))
		return true
	})
	return h.Handler.Handle(ctx, short)
}

func (h homeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	short := make([]slog.Attr, len(attrs))
	for i, attr := range attrs {
		short[i] = shortenAttr(attr)
	}
	return homeHandler{h.Handler.WithAttrs(short)}
}

func (h homeHandler) WithGroup(name string) slog.Handler {
	return homeHandler{h.Handler.WithGroup(name)}
}

func shortenAttr(attr slog.Attr) slog.Attr {
	attr.Value = attr.Value.Resolve()
	switch attr.Value.Kind() {
	case slog.KindGroup:
		group := attr.Value.Group()
		short := make([]slog.Attr, len(group))
		for i, a := range group {
			short[i] = shortenAttr(a)
		}
		attr.Value = slog.GroupValue(short...)
	case slog.KindString, slog.KindAny:
		s := fmt.Sprintf("%+v", attr.Value.Any())
		if h := shortenHome(s); h != s {
			attr.Value = slog.StringValue(h)
		}
	}
	return attr
}

func shortenHome(s string) string {
	home, err := os.UserHomeDir()
	home = filepath.Clean(home)
	if err != nil || filepath.Dir(home) == home {
		return s
	}
	sep := string(filepath.Separator)
	return strings.ReplaceAll(s, home+sep, "~"+sep)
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
