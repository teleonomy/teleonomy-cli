package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Volumes are the project's shared volume, and its disks: those machines
// boot from, and those that one machine at a time has attached besides.

// attachWait is above the control API's longest answer, 70 s: a disk takes
// some seconds to come to the machine's host.
const attachWait = 75 * time.Second

type disk struct {
	Name        string    `json:"name"`
	Kind        string    `json:"kind"`
	DisplayName string    `json:"displayName"`
	SizeBytes   string    `json:"sizeBytes"`
	Machine     string    `json:"machine"`
	CreateTime  time.Time `json:"createTime"`
	Reconciling bool      `json:"reconciling"`
}

var volumeHeader = []string{"ID", "KIND", "NAME", "SIZE", "MACHINE", "CREATED"}

func (v disk) row() []string {
	kind := strings.ToLower(strings.TrimPrefix(v.Kind, "KIND_"))
	if v.Kind == "KIND_SHARED" {
		return []string{last(v.Name), kind, "", "", "", ""}
	}
	return []string{last(v.Name), kind, v.DisplayName, size(v.SizeBytes), last(v.Machine), day(v.CreateTime)}
}

// projectVolume is the project's volume with this id (vol_…) or name; ok is
// false when it has none.
func (c *cli) projectVolume(arg string) (v disk, ok bool, err error) {
	base, err := c.projectPath()
	if err != nil {
		return v, false, err
	}
	all, _, err := list[disk](c, base+"/volumes", "volumes")
	if err != nil {
		return v, false, err
	}
	var found []disk
	var ids []string
	for _, o := range all {
		if last(o.Name) == arg || o.DisplayName == arg && arg != "" {
			found, ids = append(found, o), append(ids, last(o.Name))
		}
	}
	switch len(found) {
	case 0:
		return v, false, nil
	case 1:
		return found[0], true, nil
	}
	return v, false, fmt.Errorf("%d volumes are named %q; give the id of one: %s", len(ids), arg, strings.Join(ids, ", "))
}

func (c *cli) volumesCreate(name, sizeArg string) error {
	base, err := c.projectPath()
	if err != nil {
		return err
	}
	body := map[string]any{"displayName": name}
	if sizeArg != "" {
		n, err := parseSize(sizeArg)
		if err != nil {
			return err
		}
		body["sizeBytes"] = strconv.FormatInt(n, 10)
	}
	b, err := c.call("POST", base+"/volumes", body)
	if err != nil {
		return err
	}
	var v disk
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	return c.show(b, volumeHeader, [][]string{v.row()})
}

func (c *cli) volumesList([]string) error {
	base, err := c.projectPath()
	if err != nil {
		return err
	}
	vs, b, err := list[disk](c, base+"/volumes", "volumes")
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, v := range vs {
		rows = append(rows, v.row())
	}
	return c.show(b, volumeHeader, rows)
}

func (c *cli) volumesDelete(a []string) error {
	v, ok, err := c.projectVolume(a[0])
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the project has no volume %q", a[0])
	}
	if _, err := c.call("DELETE", "/v1/"+escapeName(v.Name), nil); err != nil {
		return err
	}
	fmt.Fprintf(c.errw, "Deleted the volume %s and its files.\n", last(v.Name))
	return nil
}

func (c *cli) volumesResize(arg, sizeArg string) error {
	if sizeArg == "" {
		return errors.New("volumes resize needs --size, the volume's new size, such as 20G")
	}
	n, err := parseSize(sizeArg)
	if err != nil {
		return err
	}
	v, ok, err := c.projectVolume(arg)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the project has no volume %q", arg)
	}
	b, v, err := c.grow(v.Name, n)
	if err != nil {
		return err
	}
	return c.show(b, volumeHeader, [][]string{v.row()})
}

// grow gives the volume a new size and waits until the guest of a running
// machine has it.
func (c *cli) grow(volume string, bytes int64) (b []byte, v disk, err error) {
	path := "/v1/" + escapeName(volume)
	b, err = c.call("PATCH", path+"?updateMask=sizeBytes", map[string]string{"sizeBytes": strconv.FormatInt(bytes, 10)})
	for end := time.Now().Add(waitLimit); err == nil; {
		v = disk{} // an answer leaves out what is false
		if err = json.Unmarshal(b, &v); err != nil || !v.Reconciling {
			break
		}
		if time.Now().After(end) {
			return b, v, fmt.Errorf("the volume is larger, but the machine does not have the room yet after %s; it gets it without doing anything", waitLimit)
		}
		time.Sleep(pollEvery)
		b, err = c.call("GET", path, nil)
	}
	return b, v, err
}

// escapeName is a resource name as a path.
func escapeName(name string) string {
	parts := strings.Split(name, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}
