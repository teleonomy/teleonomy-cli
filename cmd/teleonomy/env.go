package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// A project's environment variables live in Broker; the control API passes
// their routes through. The
// guests of the project's machines get them as their environment.

type variable struct {
	Name       string    `json:"name"`
	Key        string    `json:"key"`
	Secret     bool      `json:"secret"`
	Value      string    `json:"value"`
	UpdateTime time.Time `json:"updateTime"`
}

func (v variable) row() []string {
	value := v.Value
	if v.Secret {
		value = "(secret)"
	}
	return []string{v.Key, value, day(v.UpdateTime)}
}

// maxValue is Broker's limit on a variable's value.
const maxValue = 48 << 10

func (c *cli) variables() (string, []variable, []byte, error) {
	p, err := c.projectPath()
	if err != nil {
		return "", nil, nil, err
	}
	vs, raw, err := list[variable](c, p+"/environmentVariables", "environmentVariables")
	return p, vs, raw, err
}

// envSet creates the variable KEY of the project, or replaces its value.
// The value is read from stdin or a prompt, never an argument, as gh secret
// set does; a secret is encrypted here with Broker's public key, bound to
// the project and the key, so the control API sees only ciphertext.
func (c *cli) envSet(key string, secret bool) error {
	p, vs, _, err := c.variables()
	if err != nil {
		return err
	}
	var found *variable
	for i := range vs {
		if vs[i].Key == key {
			found = &vs[i]
		}
	}
	if found != nil && found.Secret != secret {
		kind := map[bool]string{true: "a secret", false: "not a secret"}[found.Secret]
		return usagef("%s is %s: run teleonomy env unset %s first to change that", key, kind, key)
	}
	value, err := c.readSecret()
	if err != nil {
		return err
	}
	if len(value) > maxValue || (secret && len(value) == 0) {
		clear(value)
		return usagef("the value is up to 48 KiB (a secret at least 1 byte), read from stdin")
	}
	body := map[string]any{"key": key, "secret": secret}
	field := "value"
	if secret {
		project := strings.TrimPrefix(p, "/v1/")
		ct, err := c.encrypt(value, project+"/environmentVariables:"+key)
		if err != nil {
			return err
		}
		body["encryptedValue"], field = ct, "encryptedValue"
	} else {
		body["value"] = string(value)
	}
	var b []byte
	if found == nil {
		b, err = c.call("POST", p+"/environmentVariables", body)
	} else {
		b, err = c.call("PATCH", "/v1/"+found.Name+"?"+url.Values{"updateMask": {field}}.Encode(), body)
	}
	if err != nil {
		return err
	}
	var v variable
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	return c.show(b, variableHeader, [][]string{v.row()})
}

var variableHeader = []string{"KEY", "VALUE", "UPDATED"}

// envList shows the project's variables; a secret's value is never shown,
// and Broker never returns it.
func (c *cli) envList([]string) error {
	_, vs, raw, err := c.variables()
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, v := range vs {
		rows = append(rows, v.row())
	}
	return c.show(raw, variableHeader, rows)
}

func (c *cli) envUnset(a []string) error {
	_, vs, _, err := c.variables()
	if err != nil {
		return err
	}
	for _, v := range vs {
		if v.Key == a[0] {
			_, err := c.call("DELETE", "/v1/"+v.Name, nil)
			return err
		}
	}
	return fmt.Errorf("the project has no environment variable %s", a[0])
}
