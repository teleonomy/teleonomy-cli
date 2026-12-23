package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

func (c *cli) deletionProjectPath(project string) (string, error) {
	id := project
	if !strings.HasPrefix(id, "prj_") {
		org, _, err := c.resolveOrg()
		if err != nil {
			return "", err
		}
		if id, err = c.projectID(org, project); err != nil {
			return "", err
		}
	}
	return "/v1/projects/" + url.PathEscape(id), nil
}

// orgPath is the path of a resource of the organization, such as
// "operations/op_x", the operation of a project's deletion.
func (c *cli) orgPath(rest string) (string, error) {
	orgID, _, err := c.resolveOrg()
	if err != nil {
		return "", err
	}
	return "/v1/organizations/" + url.PathEscape(orgID) + "/" + rest, nil
}

func (c *cli) projectsPreviewDelete(a []string) error {
	path, err := c.deletionProjectPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("GET", path+":previewDelete", nil)
	if err != nil {
		return err
	}
	var preview struct {
		Resources []struct {
			Kind  string
			Count int
		}
	}
	if err := json.Unmarshal(b, &preview); err != nil {
		return err
	}
	rows := make([][]string, 0, len(preview.Resources))
	for _, resource := range preview.Resources {
		rows = append(rows, []string{resource.Kind, strconv.Itoa(resource.Count)})
	}
	return c.show(b, []string{"RESOURCE", "COUNT"}, rows)
}

func (c *cli) projectsDelete(project string, force bool) error {
	path, err := c.deletionProjectPath(project)
	if err != nil {
		return err
	}
	query := url.Values{"requestId": {uuid.NewString()}}
	if force {
		query.Set("force", "true")
	}
	b, err := c.call("DELETE", path+"?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	return c.showProjectDeletion(b)
}

func (c *cli) projectsDeletionStatus(a []string) error {
	path, err := c.orgPath("operations/" + url.PathEscape(last(a[0])))
	if err != nil {
		return err
	}
	if strings.Contains(a[0], "/") && path != "/v1/"+a[0] {
		return usagef("operation %q is not in the selected organization", a[0])
	}
	b, err := c.call("GET", path, nil)
	if err != nil {
		return err
	}
	return c.showProjectDeletion(b)
}

func (c *cli) showProjectDeletion(b []byte) error {
	var op struct {
		Name     string
		Done     bool
		Metadata struct{ StatusMessage string }
		Error    *struct{ Message string }
	}
	if err := json.Unmarshal(b, &op); err != nil {
		return err
	}
	state := "DELETING"
	if op.Done {
		state = "DELETED"
	}
	message := op.Metadata.StatusMessage
	if op.Error != nil {
		state, message = "REJECTED", op.Error.Message
	}
	if err := c.show(b, []string{"OPERATION", "STATE", "MESSAGE"}, [][]string{{op.Name, state, message}}); err != nil {
		return err
	}
	if op.Error != nil {
		return fmt.Errorf("delete project: %s", message)
	}
	return nil
}
