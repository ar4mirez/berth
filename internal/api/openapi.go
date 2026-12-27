package api

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/ar4mirez/berth/internal/ops"
)

func argSchema(a Arg) map[string]any {
	s := map[string]any{}
	switch a.Type.Kind() {
	case reflect.Slice:
		s["type"], s["items"] = "array", map[string]any{"type": "string"}
	case reflect.Int:
		s["type"] = "integer"
	case reflect.Bool:
		s["type"] = "boolean"
	case reflect.Map:
		s["type"], s["additionalProperties"] = "object", map[string]any{"type": "string"}
	default:
		s["type"] = "string"
	}
	if a.Secret {
		s["format"], s["writeOnly"] = "password", true
	}
	return s
}

// access is what a caller needs for an operation: "read", "write", "restart" or "admin".
func access(op ops.Op) string {
	switch {
	case op.Admin:
		return "admin"
	case op.Restart != ops.Never:
		return "restart"
	case op.Access == ops.Write:
		return "write"
	}
	return "read"
}

var (
	specOnce sync.Once
	specJSON []byte
)

// OpenAPI is the API's OpenAPI 3.1 document, made from Routes and the tools they serve. It is
// committed as docs/api/openapi.json, which a test keeps current.
func OpenAPI() []byte {
	specOnce.Do(func() {
		b, err := json.MarshalIndent(openAPI(), "", "  ")
		if err != nil {
			panic(err)
		}
		b = append(b, '\n')
		specJSON = b
	})
	return specJSON
}

func openAPI() map[string]any {
	specs := Specs()
	errRef := map[string]any{"$ref": "#/components/schemas/Error"}
	errResp := func(what string) map[string]any {
		return map[string]any{"description": what, "content": map[string]any{"application/json": map[string]any{"schema": errRef}}}
	}
	paths := map[string]any{}
	add := func(path, method string, op map[string]any) {
		p, _ := paths[path].(map[string]any)
		if p == nil {
			p = map[string]any{}
			paths[path] = p
		}
		p[strings.ToLower(method)] = op
	}
	for _, r := range Routes {
		spec := specs[r.Tool]
		summary, _, _ := strings.Cut(spec.Description, ". ")
		op := map[string]any{
			"operationId": r.Tool, "summary": strings.TrimSuffix(summary, "."), "description": spec.Description,
			"x-berth-operation": strings.TrimSpace(spec.Cmd + " " + spec.Sub), "x-berth-access": access(spec.Op), "x-berth-about": spec.About,
		}
		var params []any
		body, required := map[string]any{}, []any{}
		for _, a := range r.Args(spec.In) {
			s := argSchema(a)
			if a.In == "body" {
				s["description"] = a.Description
				body[a.Name] = s
				if a.Required {
					required = append(required, a.Name)
				}
				continue
			}
			params = append(params, map[string]any{"name": a.Name, "in": a.In, "required": a.Required, "description": a.Description, "schema": s})
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		if len(body) > 0 {
			schema := map[string]any{"type": "object", "properties": body, "additionalProperties": false}
			if len(required) > 0 {
				schema["required"] = required
			}
			op["requestBody"] = map[string]any{"required": len(required) > 0, "content": map[string]any{"application/json": map[string]any{"schema": schema}}}
		}
		ok := map[string]any{"application/json": map[string]any{"schema": ops.SchemaOf(spec.Out)}}
		if spec.Op.Access == ops.Write {
			ok["text/event-stream"] = map[string]any{"schema": map[string]any{"type": "string",
				"description": "With Accept: text/event-stream: the operation's progress as berth.event/v1 events (start, step, output, then done or failed), then a `result` event with the document."}}
		}
		responses := map[string]any{
			"200": map[string]any{"description": "The result.", "content": ok},
			"400": errResp("The arguments don't fit."),
			"401": errResp("No token, or a wrong one (TCP only)."),
			"404": errResp("No such org, host or endpoint."),
			"409": errResp("The org isn't in a state for this (not running, say). Kind `starting`: its container is still starting; a Retry-After header says when to try again."),
			"500": errResp("The operation failed."),
		}
		if spec.Op.Access == ops.Write {
			responses["403"] = errResp("This caller may not do this: read-only, a token without the scope, or a restart without `confirm`.")
		}
		if r.Tool == "egress_hold" {
			responses["501"] = errResp("Kind `unsupported`: the org's container is from before held narrowings, and can't hold one until it is recreated. Nothing changed.")
		}
		op["responses"] = responses
		add(r.Path, r.Method, op)
	}
	add("/v1", "GET", map[string]any{"operationId": "api_info", "summary": "What is serving, and what this caller may do",
		"x-berth-access": "read", "responses": map[string]any{"200": map[string]any{"description": "The server.",
			"content": map[string]any{"application/json": map[string]any{"schema": ops.SchemaOf(reflect.TypeFor[Info]())}}}}})
	add("/v1/openapi.json", "GET", map[string]any{"operationId": "api_openapi", "summary": "This document", "x-berth-access": "read",
		"responses": map[string]any{"200": map[string]any{"description": "The OpenAPI document.", "content": map[string]any{"application/json": map[string]any{}}}}})
	add("/v1/orgs/{org}/logs/follow", "GET", map[string]any{"operationId": "org_logs_follow", "summary": "Follow an org's container log",
		"description":       "The log as server-sent events (berth.event/v1): one `output` event per line, until the client closes the connection.",
		"x-berth-operation": "logs", "x-berth-access": "read",
		"parameters": []any{map[string]any{"name": "org", "in": "path", "required": true, "schema": map[string]any{"type": "string"}}},
		"responses":  map[string]any{"200": map[string]any{"description": "The events.", "content": map[string]any{"text/event-stream": map[string]any{"schema": map[string]any{"type": "string"}}}}}})
	add("/v1/orgs/{org}/processes/{name}/logs/follow", "GET", map[string]any{"operationId": "process_logs_follow", "summary": "Follow what a supervised process prints",
		"description":       "Its output as server-sent events (berth.event/v1): the last lines, then one `output` event per line as it prints them, until the client closes the connection.",
		"x-berth-operation": "proc logs", "x-berth-access": "read",
		"parameters": []any{map[string]any{"name": "org", "in": "path", "required": true, "schema": map[string]any{"type": "string"}},
			map[string]any{"name": "name", "in": "path", "required": true, "schema": map[string]any{"type": "string"}}},
		"responses": map[string]any{"200": map[string]any{"description": "The events.", "content": map[string]any{"text/event-stream": map[string]any{"schema": map[string]any{"type": "string"}}}}}})
	add("/v1/asks/follow", "GET", map[string]any{"operationId": "asks_follow", "summary": "Follow what the owner is asked",
		"description": "Server-sent events: an `ask` event (`{\"org\":..,\"ask\":..}`, an ask of berth.firewall-asks/v1) for each open ask of every org on this machine, then for each that opens or changes; " +
			"and a `resolved` event (`{\"org\":..,\"id\":..}`) for each that closes. At most five of an org's asks are sent at a time. It runs until the client closes the connection.",
		"x-berth-operation": "fw asks", "x-berth-access": "read",
		"responses": map[string]any{"200": map[string]any{"description": "The events.", "content": map[string]any{"text/event-stream": map[string]any{"schema": map[string]any{"type": "string"}}}}}})
	str := map[string]any{"type": "string"}
	num := map[string]any{"type": "integer"}
	names := make([]any, 0, len(TerminalCommands))
	for n := range TerminalCommands {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool { return names[i].(string) < names[j].(string) })
	add("/v1/terminal", "POST", map[string]any{"operationId": "terminal", "summary": "Sign an org in, on a terminal of its own",
		"description": "Runs one of berth's sign-in commands on a pseudo-terminal, as server-sent events: `session` (its id), `output` (what it prints, as text) and `exit` (its exit code). " +
			"What it prints is a terminal's: it has escape sequences, and for a sign-in it can show the org's new token, as the command line does. It ends with the command, or when the caller goes away. It is not a shell.",
		"x-berth-access": "admin",
		"requestBody": map[string]any{"required": true, "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{
			"type": "object", "additionalProperties": false, "required": []any{"command", "org"},
			"properties": map[string]any{
				"command": map[string]any{"type": "string", "enum": names, "description": "which sign-in: signin (the org's Claude account), login (Remote Control only), gh (GitHub)"},
				"org":     map[string]any{"type": "string", "description": "the org, as in acme, or acme@box1 for one on a registered host"},
				"cols":    num, "rows": num,
			}}}}},
		"responses": map[string]any{"200": map[string]any{"description": "The events.", "content": map[string]any{"text/event-stream": map[string]any{"schema": str}}},
			"403": errResp("The caller may not: it needs the admin scope."), "409": errResp("As many terminals are open as the server runs at once.")}})
	add("/v1/terminal/{id}/input", "POST", map[string]any{"operationId": "terminal_input", "summary": "Type into a terminal, or tell it its size",
		"x-berth-access": "admin",
		"parameters":     []any{map[string]any{"name": "id", "in": "path", "required": true, "schema": str, "description": "the session's id, from its `session` event"}},
		"requestBody": map[string]any{"required": true, "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{
			"type": "object", "additionalProperties": false,
			"properties": map[string]any{"data": map[string]any{"type": "string", "writeOnly": true, "description": "what was typed; a line ends with \\r"}, "cols": num, "rows": num}}}}},
		"responses": map[string]any{"200": map[string]any{"description": "Taken."}, "404": errResp("No such terminal: it ended.")}})
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{"title": "berth", "version": Version, "license": map[string]any{"name": "Apache-2.0", "identifier": "Apache-2.0"},
			"description": "berth's API, served by `berth serve`. Each endpoint is one of berth's operations, with the rules the command line has: " +
				"an operation that changes something needs a caller that may write; one that restarts a container needs a caller that may restart, " +
				"and the org's name again as `confirm`. Secret values are never returned. Errors are berth.error/v1 documents."},
		"paths": paths,
		"components": map[string]any{
			"schemas":         map[string]any{"Error": ops.SchemaOf(reflect.TypeFor[ops.ErrorDoc]())},
			"securitySchemes": map[string]any{"token": map[string]any{"type": "http", "scheme": "bearer", "description": "For TCP. The Unix socket needs none: its file permissions are the access control."}},
		},
		"security": []any{map[string]any{}, map[string]any{"token": []any{}}},
	}
}
