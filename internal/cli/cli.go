package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
)

type Command struct {
	Summary string
	Usage   string
	Run     func(context.Context, *App, []string) error
}

type App struct {
	Name     string
	Summary  string
	Version  string
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	Commands map[string]Command
}

type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("exit %d", e.Code)
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error { return e.Err }

func Exit(code int, format string, args ...any) error {
	return &ExitError{Code: code, Err: fmt.Errorf(format, args...)}
}

// Invoke shares dispatch across the CLI, MCP and remote service. The caller
// owns the context and streams; the command registry stores no request state.
func (a *App) Invoke(ctx context.Context, name string, args []string) error {
	command, ok := a.Commands[name]
	if !ok {
		return fmt.Errorf("未知内部命令：%s", name)
	}
	err := command.Run(ctx, a, args)
	const unknown = "flag provided but not defined:"
	if err != nil && strings.HasPrefix(err.Error(), unknown) {
		return Exit(2, "未知参数：%s", strings.TrimSpace(strings.TrimPrefix(err.Error(), unknown)))
	}
	return err
}

func (a App) Run(args []string) int {
	if a.Stdin == nil {
		a.Stdin = os.Stdin
	}
	if a.Stdout == nil {
		a.Stdout = os.Stdout
	}
	if a.Stderr == nil {
		a.Stderr = os.Stderr
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		a.PrintHelp()
		return 0
	}
	_, ok := a.Commands[args[0]]
	if !ok {
		fmt.Fprintf(a.Stderr, "%s: 未知子命令 %q\n", a.Name, args[0])
		a.PrintHelpTo(a.Stderr)
		return 2
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := a.Invoke(ctx, args[0], args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		code := 1
		for _, prefix := range []string{"flag provided but not defined:", "flag needs an argument:", "invalid value ", "invalid boolean value "} {
			if strings.HasPrefix(err.Error(), prefix) {
				code = 2
				break
			}
		}
		var exit *ExitError
		if errors.As(err, &exit) {
			code = exit.Code
		}
		if err.Error() != "" {
			fmt.Fprintf(a.Stderr, "%s: %s\n", a.Name, err)
		}
		return code
	}
	return 0
}

func (a App) PrintHelp() {
	a.PrintHelpTo(a.Stdout)
}

func (a App) PrintHelpTo(w io.Writer) {
	fmt.Fprintf(w, "%s - %s\n\n用法:\n  %s <command> [options]\n\n命令:\n", a.Name, a.Summary, a.Name)
	names := make([]string, 0, len(a.Commands))
	for name := range a.Commands {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		command := a.Commands[name]
		fmt.Fprintf(w, "  %-24s %s\n", name, command.Summary)
	}
	if _, exists := a.Commands["version"]; !exists {
		fmt.Fprintf(w, "  %-24s %s\n", "version", "输出工具与协议版本")
	}
}

func NewFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	set := flag.NewFlagSet(name, flag.ContinueOnError)
	set.SetOutput(stderr)
	return set
}

func RejectArgs(set *flag.FlagSet) error {
	if set.NArg() == 0 {
		return nil
	}
	return Exit(2, "未知参数：%s", strings.Join(set.Args(), " "))
}

func RequireNoArgs(args []string, usage string) error {
	if len(args) == 0 {
		return nil
	}
	return Exit(2, "未知参数：%s；用法：%s", strings.Join(args, " "), usage)
}

func NeedValue(flags map[string]string, names ...string) (map[string]string, error) {
	for _, name := range names {
		if strings.TrimSpace(flags[name]) == "" {
			return nil, Exit(2, "缺少 --%s", name)
		}
	}
	return flags, nil
}

func WriteJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func WriteCompactJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(value)
}

func Envelope(tool, version string, payload any) map[string]any {
	return map[string]any{
		"schemaVersion": 1,
		"toolVersion":   version,
		"metricVersion": 1,
		"tool":          tool,
		"result":        payload,
	}
}

func ParseBoolFlag(value string, defaultValue bool) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return defaultValue, nil
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("不是布尔值：%q", value)
	}
}
