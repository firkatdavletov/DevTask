package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
)

func TestReadLimits(t *testing.T) {
	prefix := `not json
{"id":42,"error":{}}
{"id":1,"result":{}}
{"method":"notice"}
`
	response := `{"id":2,"result":{"rateLimitsByLimitId":{
"codex":{"primary":{"usedPercent":10.5,"windowDurationMins":300,"resetsAt":1234,"unused":true},"secondary":{"usedPercent":101,"windowDurationMins":10,"resetsAt":123}},
"second":{"secondary":{"usedPercent":0,"windowDurationMins":1,"resetsAt":2}},
"bad":{"primary":{"usedPercent":true,"windowDurationMins":1,"resetsAt":2},"secondary":{"usedPercent":10,"windowDurationMins":1.0,"resetsAt":2}}}}}`
	var requests bytes.Buffer
	buckets, reason, err := readLimits(strings.NewReader(prefix+strings.ReplaceAll(response, "\n", "")+"\n"), &requests)
	if err != nil || reason != "" {
		t.Fatalf("%v %q", err, reason)
	}
	got, _ := json.Marshal(buckets)
	want := `{"codex":{"primary":{"resetsAt":1234,"usedPercent":10.5,"windowDurationMins":300}},"second":{"secondary":{"resetsAt":2,"usedPercent":0,"windowDurationMins":1}}}`
	if string(got) != want {
		t.Error(string(got))
	}
	var methods []string
	for line := range strings.Lines(requests.String()) {
		var message object
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			t.Fatal(err)
		}
		methods = append(methods, message["method"].(string))
	}
	if !reflect.DeepEqual(methods, []string{"initialize", "initialized", "account/rateLimits/read"}) {
		t.Fatal(methods)
	}
}

func TestUnavailableLimits(t *testing.T) {
	for _, tc := range []struct{ input, reason string }{
		{"", noReply}, {`{"id":2,"result":{}}` + "\n", noLimits},
		{`{"id":1,"error":null}` + "\n", denied},
		{strings.Repeat(" ", 1<<20) + "\n", oversized},
	} {
		_, got, err := readLimits(strings.NewReader(tc.input), io.Discard)
		if got != tc.reason || err != nil {
			t.Errorf("%q, %v", got, err)
		}
	}
}

func TestAppServerOverrides(t *testing.T) {
	got, ok := appServerOverrides([]string{"--color=auto", "--add-dir", "extra", "-cfoo=1", "--config", "x=y", "--enable=a", "--disable", "b", "--ephemeral"})
	if !ok || !reflect.DeepEqual(got, []string{"-cfoo=1", "--config", "x=y", "--enable=a", "--disable", "b"}) {
		t.Fatal(got)
	}
	for _, arg := range []string{"-puser", "--profile", "--profile=user"} {
		if _, ok := appServerOverrides([]string{arg}); ok {
			t.Fatal(arg)
		}
	}
}

type failedServer struct {
	processes.Runner
	err error
}

func (s failedServer) Exchange(context.Context, processes.Command, string, func(io.Reader, io.Writer) error) error {
	return s.err
}

func TestSnapshotErrorsDoNotBlockExec(t *testing.T) {
	for _, tc := range []struct {
		failure error
		reason  string
	}{
		{context.DeadlineExceeded, "10 секунд"}, {errors.New("private diagnostic"), "Не удалось"},
	} {
		c := Client{Runner: failedServer{err: tc.failure}}
		got, err := c.snapshot(t.Context(), inputs.Config{}, ".", "log", "до")
		if err != nil || got["status"] != "unavailable" || !strings.Contains(got["reason"].(string), tc.reason) {
			t.Fatal(got, err)
		}
	}
}
