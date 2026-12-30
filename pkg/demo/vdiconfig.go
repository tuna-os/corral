package demo

import (
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"
)

// demoConfig is a ConfigMap with the settings of a pool. Like a claim, a change
// lasts until the program ends.
type demoConfig struct {
	Labels, Data map[string]string
	Version      int
}

func (c *demoConfig) object(name string) map[string]any {
	return map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": name, "namespace": poolNS, "resourceVersion": strconv.Itoa(c.Version), "labels": c.Labels},
		"data":     c.Data,
	}
}

// configCommand answers get, create and patch of a ConfigMap. handled is false for
// a list or a name that is not about pools.
func (k *demoDesks) configCommand(verb, selector, stdin string, args []string) (out []byte, handled bool, err error) {
	var in struct {
		Metadata struct {
			Name            string            `json:"name"`
			ResourceVersion string            `json:"resourceVersion"`
			Labels          map[string]string `json:"labels"`
		} `json:"metadata"`
		Data map[string]string `json:"data"`
	}
	fail := func(msg string) ([]byte, bool, error) { return []byte(msg), true, errors.New(msg) }
	switch verb {
	case "get":
		if selector == poolLabel {
			items := []any{}
			for name, c := range k.config {
				items = append(items, c.object(name))
			}
			out, err = json.Marshal(map[string]any{"items": items})
			return out, true, err
		}
		c := k.config[args[2]]
		if c == nil {
			// As before for other names: nothing, if the caller expects that.
			return []byte{}, strings.Contains(strings.Join(args, " "), "--ignore-not-found"), nil
		}
		out, err = json.Marshal(c.object(args[2]))
		return out, true, err
	case "create":
		if err := json.Unmarshal([]byte(stdin), &in); err != nil {
			return nil, true, err
		}
		if k.config[in.Metadata.Name] != nil {
			return fail("Error from server (AlreadyExists): the ConfigMap exists")
		}
		k.config[in.Metadata.Name] = &demoConfig{Labels: in.Metadata.Labels, Data: in.Data, Version: 1}
		return []byte{}, true, nil
	}
	c := k.config[args[2]]
	if c == nil {
		return nil, false, nil
	}
	if err := json.Unmarshal([]byte(flagValue(args, "-p")), &in); err != nil {
		return nil, true, err
	}
	if in.Metadata.ResourceVersion != strconv.Itoa(c.Version) {
		return fail("Error from server (Conflict): the ConfigMap has changed")
	}
	maps.Copy(c.Data, in.Data)
	c.Version++
	return []byte{}, true, nil
}
