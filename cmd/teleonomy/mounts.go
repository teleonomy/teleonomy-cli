package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// A machine mounts volumes of its project: its disks, and the shared
// volume with the project's files.

// sharedArg is the shared volume's id, projects/…/volumes/shared.
const sharedArg = "shared"

// mount is a volume of the project in a machine.
type mount struct {
	Volume   string `json:"volume"`
	Path     string `json:"path"`
	ReadOnly bool   `json:"readOnly"`
	State    string `json:"state"`
	Error    string `json:"error"` // why the last start could not mount it
}

func (c *cli) machinesAttach(machine, volume, path string, readOnly bool) error {
	m, err := c.machinePath(machine)
	if err != nil {
		return err
	}
	v, ok, err := c.projectVolume(volume)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the project has no volume %q; the shared volume is %q", volume, sharedArg)
	}
	// The shared volume has a folder of its own, /mnt/files.
	if path == "" && v.Kind != "KIND_SHARED" {
		return usagef("machines attach needs the folder to mount the volume in, such as /mnt/data")
	}
	body := map[string]any{"volume": v.Name, "path": path, "readOnly": readOnly}
	c.http.Timeout = attachWait
	b, err := c.call("POST", m+":attachVolume", body)
	if err != nil {
		return err
	}
	return c.showMounts(b)
}

func (c *cli) machinesDetach(machine, path string) error {
	m, err := c.machinePath(machine)
	if err != nil {
		return err
	}
	c.http.Timeout = attachWait
	b, err := c.call("POST", m+":detachVolume", map[string]string{"path": path})
	if err != nil {
		return err
	}
	return c.showMounts(b)
}

func (c *cli) machinesMounts(machine string) error {
	m, err := c.machinePath(machine)
	if err != nil {
		return err
	}
	b, err := c.call("GET", m, nil)
	if err != nil {
		return err
	}
	return c.showMounts(b)
}

// showMounts shows the mounts of the machine in b.
func (c *cli) showMounts(b []byte) error {
	var m struct {
		Mounts []mount `json:"mounts"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	rows := [][]string{}
	for _, mt := range m.Mounts {
		access := "read-write"
		if mt.ReadOnly {
			access = "read-only"
		}
		what, kind := last(mt.Volume), "disk"
		if what == sharedArg {
			kind = "shared"
		}
		rows = append(rows, []string{what, kind, mt.Path, access, strings.TrimPrefix(mt.State, "STATE_"), mt.Error})
	}
	return c.show(b, []string{"VOLUME", "KIND", "PATH", "ACCESS", "STATE", "ERROR"}, rows)
}
