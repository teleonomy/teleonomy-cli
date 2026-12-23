package main

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/google/uuid"
)

func sessionCommand(op string) func(*cli, []string) error {
	return func(c *cli, a []string) error {
		base, err := c.principalPath(a[0])
		if err != nil {
			return err
		}
		path := base + "/sessions"
		method := "GET"
		var body map[string]string
		switch op {
		case "send", "resume", "start":
			method = "POST"
			body = map[string]string{"text": a[len(a)-1], "requestId": uuid.NewString()}
			if op == "start" {
				body["harness"] = a[1]
			}
			if op == "resume" {
				body["session"] = strings.TrimPrefix(path, "/v1/") + "/" + a[1]
			}
			path += ":sendMessage"
		case "policy":
			method = "PATCH"
			path += "/" + url.PathEscape(a[1]) + "?updateMask=whenHeld"
			body = map[string]string{"whenHeld": a[2]}
		case "records", "turns":
			path += "/" + url.PathEscape(a[1]) + "/" + op
		case "cancel", "take":
			method = "POST"
			path += "/" + url.PathEscape(a[1])
			body = map[string]string{}
			if op == "cancel" {
				body["turn"] = strings.TrimPrefix(path, "/v1/") + "/turns/" + a[2]
				path += ":cancelTurn"
			} else {
				path += ":take"
			}
		}
		var b []byte
		if method == "GET" {
			key := op
			if op == "list" {
				key = "sessions"
			}
			_, b, err = list[map[string]any](c, path, key)
		} else {
			b, err = c.call(method, path, body)
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(c.out, string(b))
		return err
	}
}
