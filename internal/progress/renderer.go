package progress

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const clearLine = "\r\x1b[2K"

var stageNames = map[string]string{
	"planning": "Планирование", "coding": "Разработка", "review": "Review",
	"check_fix": "Исправление проверок", "review_fix": "Исправление review",
	"setup": "Подготовка окружения", "check": "Проверка",
}

var statusNames = map[string]string{
	"completed": "Готово", "passed": "Готово", "failed": "Ошибка", "interrupted": "Прервано",
}

type renderKey struct{ kind, id, stage string }

type activity struct {
	key     renderKey
	name    string
	started time.Time
}

type RenderOptions struct {
	Animated, ASCII bool
	Columns         func() int
	Clock           func() time.Time
}

type Renderer struct {
	out    io.Writer
	opts   RenderOptions
	mu     sync.Mutex
	active []activity
	frame  int
	stop   chan struct{}
	done   chan struct{}
	close  sync.Once
}

func TerminalOptions(out io.Writer) RenderOptions {
	fd, ok := out.(interface{ Fd() uintptr })
	if !ok {
		return RenderOptions{}
	}
	width, terminal := terminalWidth(fd.Fd())
	encoding, _, _ := strings.Cut(strings.ToLower(os.Getenv("PYTHONIOENCODING")), ":")
	return RenderOptions{
		Animated: terminal && os.Getenv("CI") == "" && os.Getenv("TERM") != "dumb",
		ASCII:    encoding == "ascii" || encoding == "us-ascii",
		Columns: func() int {
			if columns, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && columns > 0 {
				return columns
			}
			if current, ok := terminalWidth(fd.Fd()); ok && current > 0 {
				return current
			}
			if width > 0 {
				return width
			}
			return 80
		},
	}
}

func NewRenderer(out io.Writer, opts RenderOptions) *Renderer {
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.Columns == nil {
		opts.Columns = func() int { return 80 }
	}
	r := &Renderer{out: out, opts: opts}
	if opts.Animated {
		r.stop = make(chan struct{})
		r.done = make(chan struct{})
		go r.animate()
	}
	return r
}

func (r *Renderer) animate() {
	defer close(r.done)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-tick.C:
			r.mu.Lock()
			r.tick()
			r.mu.Unlock()
		}
	}
}

func (r *Renderer) renderOutput(value string) {
	if r.opts.ASCII {
		value = strings.Map(func(ch rune) rune {
			if ch > 127 {
				return '?'
			}
			return ch
		}, value)
	}
	fmt.Fprint(r.out, value)
	if out, ok := r.out.(interface{ Flush() error }); ok {
		_ = out.Flush()
	}
}

func (r *Renderer) tick() {
	if !r.opts.Animated || len(r.active) == 0 {
		return
	}
	last := r.active[len(r.active)-1]
	seconds := int(r.opts.Clock().Sub(last.started).Seconds())
	frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
	if r.opts.ASCII {
		frames = []rune("|/-\\")
	}
	text := []rune(fmt.Sprintf("%c %s · выполняется %02d:%02d",
		frames[r.frame], last.name, seconds/60, seconds%60))
	r.frame = (r.frame + 1) % len(frames)
	r.renderOutput(clearLine + string(text[:min(len(text), max(1, r.opts.Columns()-1))]))
}

func (r *Renderer) message(message string) {
	if r.opts.Animated {
		message = clearLine + message
	}
	r.renderOutput(message + "\n")
	r.tick()
}

func (r *Renderer) Handle(event Event) {
	r.mu.Lock()
	defer r.mu.Unlock()

	name := firstNonempty(detail(event, "name"), stageNames[event.Stage], event.Stage, "Операция")
	switch event.Kind {
	case "step":
		r.handleActivity(renderKey{kind: "step", id: detail(event, "step_id")}, event.Status, name)
		return
	case "check":
		r.handleActivity(renderKey{kind: "check", id: name, stage: event.Stage}, event.Status, name)
		return
	case "stage":
		if event.Status == "skipped" || event.Status == "reused" {
			label := "Пропущено"
			if event.Status == "reused" {
				label = "Использован результат"
			}
			reason := firstNonempty(detail(event, "reason"), detail(event, "plan_path"), "результат сохранён")
			r.message(fmt.Sprintf("[%s] %s: %s", label, name, reason))
			return
		}
	case "retry":
		r.message(fmt.Sprintf("Повтор %s: %s/%s", name,
			firstNonempty(detail(event, "iteration"), "None"), firstNonempty(detail(event, "limit"), "None")))
		return
	}
	if event.Message != "" {
		r.message(event.Message)
	}
}

func (r *Renderer) handleActivity(key renderKey, status, name string) {
	index := slices.IndexFunc(r.active, func(entry activity) bool { return entry.key == key })
	if status == "started" {
		entry := activity{key, name, r.opts.Clock()}
		if index < 0 {
			r.active = append(r.active, entry)
		} else {
			r.active[index] = entry
		}
		if r.opts.Animated {
			r.tick()
		} else {
			r.message("[Начато] " + name)
		}
		return
	}
	now := r.opts.Clock()
	started := now
	if index >= 0 {
		started = r.active[index].started
		r.active = slices.Delete(r.active, index, index+1)
	}
	label := firstNonempty(statusNames[status], status)
	r.message(fmt.Sprintf("[%s] %s — %.1f с", label, name, now.Sub(started).Seconds()))
}

func detail(event Event, key string) string {
	if value := event.Details[key]; value != nil {
		return fmt.Sprint(value)
	}
	return ""
}

func firstNonempty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func (r *Renderer) Close() {
	r.close.Do(func() {
		if r.opts.Animated {
			close(r.stop)
			<-r.done
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.opts.Animated {
			r.renderOutput(clearLine)
		}
		r.active = nil
	})
}
