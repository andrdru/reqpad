package curlimport_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrdru/reqpad/functions"
	"github.com/andrdru/reqpad/internal/compiler"
	"github.com/andrdru/reqpad/internal/curlimport"
	"github.com/andrdru/reqpad/internal/scenario"
)

func TestParse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		check func(t *testing.T, req *curlimport.ParsedRequest)
	}{
		{
			name: "devtools multiline",
			input: `curl 'https://api.example.local/v1/users?active=true' \
  -H 'accept: application/json' \
  -H 'content-type: application/json' \
  --data-raw '{"company_id":12345,"username":"test"}' \
  --compressed`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if req.Method != "POST" || req.URL != "https://api.example.local/v1/users?active=true" {
					t.Fatalf("method/url = %q %q", req.Method, req.URL)
				}

				if len(req.Headers) != 2 || req.Headers[0].Name != "accept" || req.Headers[1].Value != "application/json" {
					t.Fatalf("headers = %+v", req.Headers)
				}

				if req.RawBody() != `{"company_id":12345,"username":"test"}` || !req.Compressed {
					t.Fatalf("body/compressed = %q %v", req.RawBody(), req.Compressed)
				}
			},
		},
		{
			name: "postman",
			input: `curl --location --request PUT 'https://postman-echo.com/put' \
--header 'Content-Type: application/json' \
--header 'Authorization: Bearer TOKEN' \
--data '{"key":"val"}'`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if req.Method != "PUT" || !req.ExplicitMethod {
					t.Fatalf("method = %q explicit=%v", req.Method, req.ExplicitMethod)
				}

				if len(req.Headers) != 2 || req.Headers[1].Name != "Authorization" {
					t.Fatalf("headers = %+v", req.Headers)
				}

				if req.RawBody() != `{"key":"val"}` {
					t.Fatalf("body = %q", req.RawBody())
				}
			},
		},
		{
			name:  "form",
			input: `curl -F 'file=@/tmp/a.txt' -F 'name=value' https://x/upload`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if req.Method != "POST" || len(req.Form) != 2 {
					t.Fatalf("method=%q form=%+v", req.Method, req.Form)
				}

				if !req.Form[0].File || req.Form[0].Name != "file" || req.Form[1].File || req.Form[1].Value != "value" {
					t.Fatalf("form = %+v", req.Form)
				}
			},
		},
		{
			name:  "data-urlencode",
			input: `curl --data-urlencode 'q=hello world' --data-urlencode 'raw@file' -X POST https://x/search`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if req.Method != "POST" || len(req.Data) != 2 {
					t.Fatalf("method=%q data=%+v", req.Method, req.Data)
				}

				for _, d := range req.Data {
					if d.Kind != curlimport.DataURLEncode {
						t.Fatalf("kind = %v", d.Kind)
					}
				}
			},
		},
		{
			name:  "get mode",
			input: `curl -G -d 'a=1' -d 'b=2' https://x/q`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if req.Method != "GET" || req.URL != "https://x/q?a=1&b=2" || len(req.Data) != 0 {
					t.Fatalf("method=%q url=%q data=%+v", req.Method, req.URL, req.Data)
				}
			},
		},
		{
			name:  "no body",
			input: `curl https://x/get`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if req.Method != "GET" || req.URL != "https://x/get" {
					t.Fatalf("method=%q url=%q", req.Method, req.URL)
				}
			},
		},
		{
			name:  "json flag",
			input: `curl --json '{"a":1}' https://x/api`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if req.Method != "POST" || !req.JSON {
					t.Fatalf("method=%q json=%v", req.Method, req.JSON)
				}

				if len(req.Headers) != 2 || !req.Headers[0].Derived || req.Headers[0].Name != "Content-Type" {
					t.Fatalf("headers = %+v", req.Headers)
				}
			},
		},
		{
			name:  "attached short flags and noop cluster",
			input: `curl -sS -L -XPUT -H"X-Test: value" https://x/a`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if req.Method != "PUT" || len(req.Headers) != 1 || req.Headers[0].Name != "X-Test" {
					t.Fatalf("method=%q headers=%+v", req.Method, req.Headers)
				}

				if len(req.Ignored) != 3 {
					t.Fatalf("ignored = %v", req.Ignored)
				}
			},
		},
		{
			name:  "ansi-c quote",
			input: `curl -H $'X-Test: a\nb' https://x`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if len(req.Headers) != 1 || req.Headers[0].Value != "a\nb" {
					t.Fatalf("headers = %+v", req.Headers)
				}
			},
		},
		{
			name:  "auth flags",
			input: `curl -u user:pass -b 'a=b' -A 'agent/1' -e 'https://ref' https://x`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if req.User != "user:pass" || len(req.Cookies) != 1 || req.UserAgent != "agent/1" || req.Referer != "https://ref" {
					t.Fatalf("req = %+v", req)
				}
			},
		},
		{
			name:  "prompt prefix",
			input: `$ curl https://x/p`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if req.URL != "https://x/p" {
					t.Fatalf("url = %q", req.URL)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			req, err := curlimport.Parse(tt.input)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			tt.check(t, req)
		})
	}
}

func TestParseErrors(t *testing.T) {
	t.Parallel()

	tests := []string{
		"",
		"wget https://x",
		"curl",
		"curl --unknown https://x",
		"curl -H",
		"curl --header",
		"curl -H 'no colon' https://x",
		"curl -F 'noequals' https://x",
		"curl https://a https://b",
		"curl 'https://x",
		`curl "https://x`,
		"curl $'https://x",
		"curl -Z https://x",
		"curl --compressed=1 https://x",
		"curl -Gx https://x",
		"curl -X 'GET; touch /tmp/x' https://x",
		"curl -X $'get; $\\163\\150' https://x",
		"curl -X 'PO ST' https://x",
	}

	for _, input := range tests {
		t.Run(input, func(t *testing.T) {
			t.Parallel()

			if _, err := curlimport.Parse(input); !errors.Is(err, curlimport.ErrParse) {
				t.Fatalf("err = %v, want ErrParse", err)
			}
		})
	}
}

func TestClassify(t *testing.T) {
	t.Parallel()

	input := `curl -X POST 'https://api.example.local/v1/items?active={{active}}&limit=10' \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: ' \
  -H 'X-Request-Id: fixed' \
  -H 'X-Custom: value' \
  -d '{"company_id":12345,"username":"","profile":{"city":"{{city}}"},"tags":["a"],"status":"ok"}'`

	req, err := curlimport.Parse(input)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	fields := curlimport.Classify(req)
	byID := map[string]curlimport.Field{}
	for _, f := range fields {
		byID[f.ID] = f
	}

	checks := []struct {
		id   string
		role curlimport.Role
		name string
	}{
		{id: "base_url", role: curlimport.RoleInput, name: "API_URL"},
		{id: "query:0", role: curlimport.RoleInput},
		{id: "query:1", role: curlimport.RoleHardcode},
		{id: "header:0", role: curlimport.RoleHardcode},
		{id: "header:1", role: curlimport.RoleRandom, name: "IDEMPOTENCY_KEY"},
		{id: "header:2", role: curlimport.RoleRandom, name: "X_REQUEST_ID"},
		{id: "header:3", role: curlimport.RoleHardcode, name: "X_CUSTOM"},
		{id: "body:/company_id", role: curlimport.RoleHardcode, name: "COMPANY_ID"},
		{id: "body:/username", role: curlimport.RoleInput, name: "USERNAME"},
		{id: "body:/profile/city", role: curlimport.RoleInput, name: "CITY"},
		{id: "body:/tags/0", role: curlimport.RoleHardcode, name: "TAGS"},
	}

	for _, c := range checks {
		f, ok := byID[c.id]
		if !ok {
			t.Fatalf("field %s not found; fields=%+v", c.id, fields)
		}

		if f.Role != c.role {
			t.Fatalf("field %s role = %q, want %q", c.id, f.Role, c.role)
		}

		if c.name != "" && f.VarName != c.name {
			t.Fatalf("field %s var = %q, want %q", c.id, f.VarName, c.name)
		}
	}

	reservedReq, err := curlimport.Parse(`curl -H 'Status: ok' -d '{"status":"x"}' https://x`)
	if err != nil {
		t.Fatalf("Parse reserved: %v", err)
	}

	for _, f := range curlimport.Classify(reservedReq) {
		if f.VarName == "STATUS" {
			t.Fatalf("reserved var name allowed: %+v", f)
		}
	}
}

func TestClassifyOtherFields(t *testing.T) {
	t.Parallel()

	input := `curl -F 'note={{note}}' -F 'file=@/tmp/a' --data-urlencode 'q=hello' -u user:pass -b 'a=b' -A 'agent' -e 'https://ref' https://x`

	req, err := curlimport.Parse(input)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	fields := curlimport.Classify(req)
	byKind := map[curlimport.FieldKind][]curlimport.Field{}

	for _, f := range fields {
		byKind[f.Kind] = append(byKind[f.Kind], f)
	}

	if len(byKind[curlimport.KindForm]) != 2 {
		t.Fatalf("form fields = %+v", byKind[curlimport.KindForm])
	}

	if byKind[curlimport.KindForm][0].Role != curlimport.RoleInput {
		t.Fatalf("placeholder form field role = %q", byKind[curlimport.KindForm][0].Role)
	}

	if byKind[curlimport.KindForm][1].Role != curlimport.RoleHardcode || !byKind[curlimport.KindForm][1].File {
		t.Fatalf("file form field = %+v", byKind[curlimport.KindForm][1])
	}

	for _, kind := range []curlimport.FieldKind{
		curlimport.KindDataURLEncode, curlimport.KindUser, curlimport.KindCookie,
		curlimport.KindUserAgent, curlimport.KindReferer,
	} {
		if len(byKind[kind]) != 1 {
			t.Fatalf("kind %s fields = %+v", kind, byKind[kind])
		}
	}
}

func TestToScenarioRoundTrip(t *testing.T) {
	t.Parallel()

	inputs := []string{
		`curl 'https://api.example.local/v1/users?active=true' \
  -H 'accept: application/json' \
  -H 'content-type: application/json' \
  -H 'Idempotency-Key: ' \
  --data-raw '{"company_id":12345,"username":"test","note":"it'"'"'s ok"}' \
  --compressed`,
		`curl --request PUT 'https://postman-echo.com/put' \
--header 'Content-Type: application/json' \
--header 'Authorization: Bearer TOKEN' \
--data '{"key":"val"}'`,
		`curl -F 'file=@/tmp/a.txt' -F 'name={{name}}' https://x/upload`,
		`curl --data-urlencode 'q=hello world' -X POST https://x/search`,
		`curl -G -d 'a=1' -d 'b=2' https://x/q`,
		`curl https://x/get`,
		`curl --json '{"a":1}' https://x/api`,
		`curl 'https://x/q?term={{term}}' -u 'user:pass' -b 'a=b' -A 'agent/1' -e 'https://ref'`,
	}

	for _, input := range inputs {
		t.Run(input, func(t *testing.T) {
			t.Parallel()

			req, err := curlimport.Parse(input)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			_, yaml, err := curlimport.ToScenario(req, nil)
			if err != nil {
				t.Fatalf("ToScenario: %v\n%s", err, yaml)
			}

			reloaded, perr := scenario.Parse(yaml, "")
			if perr != nil {
				t.Fatalf("Parse generated: %v\n%s", perr, yaml)
			}

			reg := functions.NewRegistry()
			if regErr := reg.RegisterMap(functions.Builtins()); regErr != nil {
				t.Fatalf("builtins: %v", regErr)
			}

			if errs := scenario.Validate(reloaded, reg); len(errs) > 0 {
				t.Fatalf("Validate generated: %v\n%s", errs, yaml)
			}

			scriptText, err := compiler.Compile(reloaded, compiler.Options{})
			if err != nil {
				t.Fatalf("Compile generated: %v\n%s", err, yaml)
			}

			assertBashSyntax(t, scriptText)
		})
	}
}

func TestToScenarioRolesAndStructure(t *testing.T) {
	t.Parallel()

	input := `curl -X POST 'https://api.example.local/users' \
  -H 'Idempotency-Key: ' \
  -H 'X-Custom: value' \
  -d '{"company_id":12345,"username":"","count":7}'`

	req, err := curlimport.Parse(input)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	_, yaml, err := curlimport.ToScenario(req, map[string]curlimport.Role{
		"header:1":       curlimport.RoleInput,
		"body:/username": curlimport.RoleInput,
		"body:/count":    curlimport.RoleInput,
	})
	if err != nil {
		t.Fatalf("ToScenario: %v\n%s", err, yaml)
	}

	checks := []string{
		`API_URL: "https://api.example.local"`,
		"IDEMPOTENCY_KEY: RAND_UUID()",
		"X_CUSTOM: \"value\"",
		"USERNAME: \"\"",
		"COUNT: 7",
		`${API_URL}/users`,
		`-H "Idempotency-Key: ${IDEMPOTENCY_KEY}"`,
		`-H "X-Custom: ${X_CUSTOM}"`,
		`"username": "${USERNAME}"`,
		`"count": ${COUNT}`,
	}

	for _, want := range checks {
		if !strings.Contains(yaml, want) {
			t.Fatalf("yaml missing %q:\n%s", want, yaml)
		}
	}

	sc, err := scenario.Parse(yaml, "")
	if err != nil {
		t.Fatalf("Parse: %v\n%s", err, yaml)
	}

	if v, ok := sc.Var("COUNT"); !ok || v.Type != scenario.TypeNumber || v.Literal != "7" {
		t.Fatalf("COUNT var = %+v", v)
	}

	if v, ok := sc.Var("IDEMPOTENCY_KEY"); !ok || !v.IsGenerator() {
		t.Fatalf("IDEMPOTENCY_KEY var = %+v", v)
	}
}

func TestToScenarioQueryVar(t *testing.T) {
	t.Parallel()

	req, err := curlimport.Parse(`curl 'https://x/q?term={{term}}&limit=10'`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	_, yaml, err := curlimport.ToScenario(req, nil)
	if err != nil {
		t.Fatalf("ToScenario: %v\n%s", err, yaml)
	}

	if !strings.Contains(yaml, `${API_URL}/q?term=${TERM}&limit=10`) {
		t.Fatalf("yaml = \n%s", yaml)
	}

	if !strings.Contains(yaml, "TERM:") {
		t.Fatalf("TERM var missing:\n%s", yaml)
	}
}

func TestToScenarioErrors(t *testing.T) {
	t.Parallel()

	req, err := curlimport.Parse(`curl -H 'X: y' https://x`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if _, _, nerr := curlimport.ToScenario(nil, nil); !errors.Is(nerr, curlimport.ErrParse) {
		t.Fatalf("nil err = %v", nerr)
	}

	if _, _, rerr := curlimport.ToScenario(req, map[string]curlimport.Role{"header:0": "nope"}); !errors.Is(rerr, curlimport.ErrRole) {
		t.Fatalf("bad role err = %v", rerr)
	}

	if _, _, uerr := curlimport.ToScenario(req, map[string]curlimport.Role{"header:9": curlimport.RoleInput}); !errors.Is(uerr, curlimport.ErrUnknownField) {
		t.Fatalf("unknown field err = %v", uerr)
	}

	unsupported, err := curlimport.Parse(`curl -H 'X: pre ${env}' https://x`)
	if err != nil {
		t.Fatalf("Parse unsupported: %v", err)
	}

	if _, _, serr := curlimport.ToScenario(unsupported, nil); !errors.Is(serr, curlimport.ErrUnsupportedValue) {
		t.Fatalf("unsupported err = %v", serr)
	}
}

func assertBashSyntax(t *testing.T, script string) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "script.sh")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}

	cmd := exec.CommandContext(context.Background(), "bash", "-n", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bash -n failed: %v\n%s", err, string(out))
	}
}

func TestToScenarioBaseURLRole(t *testing.T) {
	t.Parallel()

	req, err := curlimport.Parse(`curl https://api.example.local/path`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	_, yaml, err := curlimport.ToScenario(req, map[string]curlimport.Role{"base_url": curlimport.RoleHardcode})
	if err != nil {
		t.Fatalf("ToScenario: %v\n%s", err, yaml)
	}

	if strings.Contains(yaml, "API_URL") || !strings.Contains(yaml, `"https://api.example.local/path"`) {
		t.Fatalf("base_url hardcode not applied:\n%s", yaml)
	}

	randomRoles := map[string]curlimport.Role{"base_url": curlimport.RoleRandom}
	if _, _, rerr := curlimport.ToScenario(req, randomRoles); !errors.Is(rerr, curlimport.ErrRole) {
		t.Fatalf("base_url random err = %v, want ErrRole", rerr)
	}
}

func TestJSONPointerIDs(t *testing.T) {
	t.Parallel()

	req, err := curlimport.Parse(`curl -d '{"a.b":1,"a":{"b":2},"x/y":3,"t~":4}' https://x`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	fields := curlimport.Classify(req)
	ids := map[string]bool{}
	for _, f := range fields {
		ids[f.ID] = true
	}

	for _, want := range []string{"body:/a.b", "body:/a/b", "body:/x~1y", "body:/t~0"} {
		if !ids[want] {
			t.Fatalf("missing id %q in %+v", want, fields)
		}
	}

	_, yaml, err := curlimport.ToScenario(req, map[string]curlimport.Role{
		"body:/a.b": curlimport.RoleInput,
		"body:/a/b": curlimport.RoleInput,
	})
	if err != nil {
		t.Fatalf("ToScenario: %v\n%s", err, yaml)
	}

	if !strings.Contains(yaml, `"a.b": ${B}`) || !strings.Contains(yaml, `"b": ${B_2}`) {
		t.Fatalf("pointer roles not applied:\n%s", yaml)
	}
}

func TestToScenarioControlCharsRejected(t *testing.T) {
	t.Parallel()

	inputs := []string{
		`curl -H $'X-Test: a\nb' https://x`,
		"curl -H $'X-Test: a\rb' https://x",
		"curl -d 'line1\nline2' https://x",
		`curl $'https://x/a\nb'`,
		"curl -F $'name=a\nb' https://x",
	}

	for _, input := range inputs {
		t.Run(input, func(t *testing.T) {
			t.Parallel()

			req, err := curlimport.Parse(input)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			if _, _, err := curlimport.ToScenario(req, nil); !errors.Is(err, curlimport.ErrUnsupportedValue) {
				t.Fatalf("err = %v, want ErrUnsupportedValue", err)
			}
		})
	}
}

func TestToScenarioJSONEscapedNewlineAllowed(t *testing.T) {
	t.Parallel()

	req, err := curlimport.Parse(`curl -d '{"text":"a\nb"}' https://x`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	_, yaml, err := curlimport.ToScenario(req, nil)
	if err != nil {
		t.Fatalf("ToScenario: %v\n%s", err, yaml)
	}

	if !strings.Contains(yaml, `\n`) {
		t.Fatalf("escaped newline lost:\n%s", yaml)
	}
}

func TestToScenarioDeepJSONFallback(t *testing.T) {
	t.Parallel()

	deep := strings.Repeat("[", 100) + "1" + strings.Repeat("]", 100)
	req, err := curlimport.Parse(`curl -d '` + deep + `' https://x`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	_, yaml, err := curlimport.ToScenario(req, nil)
	if err != nil {
		t.Fatalf("ToScenario: %v\n%s", err, yaml)
	}

	if !strings.Contains(yaml, "-d '[[[[") {
		t.Fatalf("expected raw body fallback:\n%s", yaml)
	}
}

func TestParseEdgeFixes(t *testing.T) {
	t.Parallel()

	t.Run("get with fragment", func(t *testing.T) {
		t.Parallel()

		req, err := curlimport.Parse(`curl -G -d 'a=1' 'https://x/p?b=2#frag'`)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}

		if req.URL != "https://x/p?b=2&a=1#frag" {
			t.Fatalf("url = %q", req.URL)
		}
	})

	t.Run("get file urlencode rejected", func(t *testing.T) {
		t.Parallel()

		if _, err := curlimport.Parse(`curl -G --data-urlencode 'q@/tmp/f' https://x`); !errors.Is(err, curlimport.ErrParse) {
			t.Fatalf("err = %v, want ErrParse", err)
		}
	})

	t.Run("json headers after flag", func(t *testing.T) {
		t.Parallel()

		req, err := curlimport.Parse(`curl --json '{"a":1}' -H 'Content-Type: text/plain' https://x`)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}

		count := 0

		for _, h := range req.Headers {
			if strings.EqualFold(h.Name, "Content-Type") {
				count++
			}
		}

		if count != 1 || req.Headers[0].Derived {
			t.Fatalf("headers = %+v", req.Headers)
		}
	})

	t.Run("empty header semicolon", func(t *testing.T) {
		t.Parallel()

		req, err := curlimport.Parse(`curl -H 'X-Empty;' https://x`)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}

		if len(req.Headers) != 1 || req.Headers[0].Name != "X-Empty" || req.Headers[0].Value != "" {
			t.Fatalf("headers = %+v", req.Headers)
		}

		_, yaml, err := curlimport.ToScenario(req, nil)
		if err != nil {
			t.Fatalf("ToScenario: %v", err)
		}

		if !strings.Contains(yaml, "X-Empty") {
			t.Fatalf("empty header lost:\n%s", yaml)
		}
	})

	t.Run("fragment query not classified", func(t *testing.T) {
		t.Parallel()

		req, err := curlimport.Parse(`curl 'https://x/p#frag?x={{v}}'`)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}

		for _, f := range curlimport.Classify(req) {
			if f.Kind == curlimport.KindQuery {
				t.Fatalf("fragment query classified: %+v", f)
			}
		}
	})

	t.Run("empty data preserved", func(t *testing.T) {
		t.Parallel()

		req, err := curlimport.Parse(`curl -d '' https://x`)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}

		_, yaml, err := curlimport.ToScenario(req, nil)
		if err != nil {
			t.Fatalf("ToScenario: %v", err)
		}

		if !strings.Contains(yaml, `-d "${BODY}"`) {
			t.Fatalf("empty body lost:\n%s", yaml)
		}
	})
}

func TestToScenarioJSONRoleValidation(t *testing.T) {
	t.Parallel()

	req, err := curlimport.Parse(`curl -d '{"n":1,"s":"ok","o":{}}' https://x`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	tests := []struct {
		name  string
		roles map[string]curlimport.Role
		want  error
	}{
		{name: "random number", roles: map[string]curlimport.Role{"body:/n": curlimport.RoleRandom}, want: curlimport.ErrRole},
		{name: "object var", roles: map[string]curlimport.Role{"body:/o": curlimport.RoleInput}, want: curlimport.ErrRole},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if _, _, terr := curlimport.ToScenario(req, tt.roles); !errors.Is(terr, tt.want) {
				t.Fatalf("err = %v, want %v", terr, tt.want)
			}
		})
	}

	quoted, err := curlimport.Parse(`curl -d '{"s":"a\"b"}' https://x`)
	if err != nil {
		t.Fatalf("Parse quoted: %v", err)
	}

	if _, _, qerr := curlimport.ToScenario(quoted, map[string]curlimport.Role{"body:/s": curlimport.RoleInput}); !errors.Is(qerr, curlimport.ErrUnsupportedValue) {
		t.Fatalf("quoted string var err = %v, want ErrUnsupportedValue", qerr)
	}
}

func TestToScenarioSingleQuoteAndCommentRoundTrip(t *testing.T) {
	t.Parallel()

	req, err := curlimport.Parse(`curl -d '{"a":"it'"'"'s","b":"x // y"}' https://x`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	_, yaml, err := curlimport.ToScenario(req, nil)
	if err != nil {
		t.Fatalf("ToScenario: %v\n%s", err, yaml)
	}

	sc, err := scenario.Parse(yaml, "")
	if err != nil {
		t.Fatalf("scenario.Parse: %v\n%s", err, yaml)
	}

	reg := functions.NewRegistry()
	if regErr := reg.RegisterMap(functions.Builtins()); regErr != nil {
		t.Fatalf("builtins: %v", regErr)
	}

	if errs := scenario.Validate(sc, reg); len(errs) > 0 {
		t.Fatalf("Validate: %v\n%s", errs, yaml)
	}

	compiled, err := compiler.Compile(sc, compiler.Options{})
	if err != nil {
		t.Fatalf("Compile: %v\n%s", err, yaml)
	}

	assertBashSyntax(t, compiled)

	if !strings.Contains(compiled, "// y") {
		t.Fatalf("comment stripped from command:\n%s", compiled)
	}
}

func TestParseInvariantFixes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		check func(t *testing.T, req *curlimport.ParsedRequest)
	}{
		{
			name:  "get with json flag is GET",
			input: `curl -G --json '{"a":1}' https://x`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if req.Method != "GET" {
					t.Fatalf("method = %q, want GET", req.Method)
				}
			},
		},
		{
			name:  "short fail flag",
			input: `curl -sfL https://x`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if req.Method != "GET" || len(req.Ignored) != 3 {
					t.Fatalf("req = %+v", req)
				}
			},
		},
		{
			name:  "get flag not last in cluster",
			input: `curl -Gs https://x`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if !req.GetMode {
					t.Fatalf("GetMode = false")
				}
			},
		},
		{
			name:  "ansi hex partial",
			input: `curl -H $'X: \x4g' https://x`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if len(req.Headers) != 1 || req.Headers[0].Value != "\x04g" {
					t.Fatalf("headers = %+v", req.Headers)
				}
			},
		},
		{
			name:  "locale double quote",
			input: `curl -H $"X: y" https://x`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if len(req.Headers) != 1 || req.Headers[0].Name != "X" {
					t.Fatalf("headers = %+v", req.Headers)
				}
			},
		},
		{
			name:  "urlencoded space in get",
			input: `curl -G --data-urlencode 'q=hello world' https://x`,
			check: func(t *testing.T, req *curlimport.ParsedRequest) {
				if req.URL != "https://x?q=hello%20world" {
					t.Fatalf("url = %q", req.URL)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			req, err := curlimport.Parse(tt.input)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			tt.check(t, req)
		})
	}
}

func TestClassifyEncodedQueryAndFlag(t *testing.T) {
	t.Parallel()

	req, err := curlimport.Parse(`curl 'https://x/q?term=a%20b&flag'`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	fields := curlimport.Classify(req)
	for _, f := range fields {
		if f.Kind != curlimport.KindQuery {
			continue
		}

		if f.ID == "query:0" && f.Role != curlimport.RoleHardcode {
			t.Fatalf("encoded query must be hardcode: %+v", f)
		}

		if f.ID == "query:1" {
			t.Fatalf("query without = must not be a field: %+v", f)
		}
	}

	_, _, err = curlimport.ToScenario(req, map[string]curlimport.Role{"query:0": curlimport.RoleInput})
	if err != nil {
		t.Fatalf("ToScenario: %v", err)
	}
}

func TestCodeReviewFixes(t *testing.T) {
	t.Parallel()

	t.Run("form-string keeps literal flag", func(t *testing.T) {
		t.Parallel()

		req, err := curlimport.Parse(`curl --form-string 'note=@/etc/passwd' https://x`)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}

		_, yaml, err := curlimport.ToScenario(req, nil)
		if err != nil {
			t.Fatalf("ToScenario: %v", err)
		}

		if !strings.Contains(yaml, `--form-string "note=@/etc/passwd"`) {
			t.Fatalf("form-string lost:\n%s", yaml)
		}
	})

	t.Run("data-raw flag preserved", func(t *testing.T) {
		t.Parallel()

		req, err := curlimport.Parse(`curl --data-raw '@/etc/passwd' https://x`)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}

		_, yaml, err := curlimport.ToScenario(req, nil)
		if err != nil {
			t.Fatalf("ToScenario: %v", err)
		}

		if !strings.Contains(yaml, `--data-raw '@/etc/passwd'`) {
			t.Fatalf("data-raw flag lost:\n%s", yaml)
		}
	})

	t.Run("data-urlencode empty name", func(t *testing.T) {
		t.Parallel()

		req, err := curlimport.Parse(`curl -G --data-urlencode '=hello world' https://x`)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}

		if req.URL != "https://x?hello%20world" {
			t.Fatalf("url = %q", req.URL)
		}
	})

	t.Run("data-urlencode placeholder role", func(t *testing.T) {
		t.Parallel()

		req, err := curlimport.Parse(`curl --data-urlencode 'q={{term}}' -X POST https://x`)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}

		found := false

		for _, f := range curlimport.Classify(req) {
			if f.Kind == curlimport.KindDataURLEncode {
				found = true

				if f.Role != curlimport.RoleInput {
					t.Fatalf("role = %q, want input", f.Role)
				}
			}
		}

		if !found {
			t.Fatalf("data_urlencode field missing")
		}
	})

	t.Run("duplicate json keys fall back to raw", func(t *testing.T) {
		t.Parallel()

		req, err := curlimport.Parse(`curl -d '{"a":"{{x}}","a":"{{y}}"}' https://x`)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}

		_, yaml, err := curlimport.ToScenario(req, nil)
		if err != nil {
			t.Fatalf("ToScenario: %v\n%s", err, yaml)
		}

		if !strings.Contains(yaml, `{{x}}`) || !strings.Contains(yaml, `{{y}}`) {
			t.Fatalf("duplicate values lost:\n%s", yaml)
		}
	})

	t.Run("json newline default rejected as var", func(t *testing.T) {
		t.Parallel()

		req, err := curlimport.Parse(`curl -d '{"s":"\n"}' https://x`)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}

		for _, f := range curlimport.Classify(req) {
			if f.Kind == curlimport.KindBody && f.Role == curlimport.RoleInput {
				t.Fatalf("control string classified input: %+v", f)
			}
		}

		roles := map[string]curlimport.Role{"body:/s": curlimport.RoleInput}
		if _, _, err := curlimport.ToScenario(req, roles); !errors.Is(err, curlimport.ErrUnsupportedValue) {
			t.Fatalf("err = %v, want ErrUnsupportedValue", err)
		}
	})
}
