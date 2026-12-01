package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"newton/internal/domain"
)

// envelope is the JSON shape of every command (§9.2, §14.4):
//
//	{"ok":true,"data":{…}}
//	{"ok":false,"error":{"code","message","detail","hint"}}
//
// stdout is data and stderr is progress/logs, so `newton … | jq` works and a
// log line cannot corrupt the document.
type envelope struct {
	OK    bool       `json:"ok"`
	Data  any        `json:"data,omitempty"`
	Error *errorBody `json:"error,omitempty"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Detail  string `json:"detail,omitempty"`
	Hint    string `json:"hint,omitempty"`
}

// emitSuccess prints data on stdout as JSON, or calls human for text output.
// --quiet suppresses the human line but never the JSON document: a script that
// asked for JSON and also passed --quiet still gets its data.
func (a *appCLI) emitSuccess(data any, human func(w io.Writer)) {
	if a.json {
		_ = json.NewEncoder(a.stdout).Encode(envelope{OK: true, Data: data})
		return
	}
	if a.quiet {
		return
	}
	human(a.stdout)
}

// printError renders an error on the appropriate channel. A silent error has
// already been reported by the command (doctor's unhealthy report).
func (a *appCLI) printError(err error) {
	if err == nil {
		return
	}
	var silent interface{ Silent() bool }
	if errors.As(err, &silent) && silent.Silent() {
		return
	}

	problems := typedErrors(err)
	if a.json {
		body := errorBody{Code: codeInternal, Message: err.Error()}
		var usage *usageError
		switch {
		case errors.As(err, &usage):
			body = errorBody{Code: codeUsage, Message: usage.Error()}
		case len(problems) > 0:
			messages := make([]string, 0, len(problems))
			for _, problem := range problems {
				messages = append(messages, problem.Message)
				if body.Hint == "" {
					body.Hint = problem.Hint
				}
				if body.Detail == "" {
					body.Detail = problem.Detail
				}
			}
			body.Code = string(problems[0].Code)
			body.Message = strings.Join(messages, "\n")
		}
		_ = json.NewEncoder(a.stdout).Encode(envelope{OK: false, Error: &body})
		return
	}

	if len(problems) == 0 {
		fmt.Fprintf(a.stderr, "newton: %s\n", err.Error())
		return
	}
	for _, problem := range problems {
		fmt.Fprintf(a.stderr, "newton: %s\n", problem.Message)
		if problem.Hint != "" {
			fmt.Fprintf(a.stderr, "  hint: %s\n", problem.Hint)
		}
	}
}

// typedErrors flattens errors.Join output so one bad config file reports one
// line per bad key (§6.3) instead of only the first.
func typedErrors(err error) []*domain.Error {
	if err == nil {
		return nil
	}
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		var out []*domain.Error
		for _, child := range joined.Unwrap() {
			out = append(out, typedErrors(child)...)
		}
		return out
	}
	var typed *domain.Error
	if errors.As(err, &typed) {
		return []*domain.Error{typed}
	}
	return nil
}
