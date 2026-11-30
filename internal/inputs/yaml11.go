package inputs

import (
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The YAML library parses structure, but PyYAML's SafeLoader uses a different
// implicit scalar resolver. Match its patterns before interpreting card fields.
var yamlImplicitTags = []struct {
	tag     string
	pattern *regexp.Regexp
}{
	{"!!bool", regexp.MustCompile(`^(yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)$`)},
	{"!!float", regexp.MustCompile(`^([-+]?[0-9][0-9_]*\.[0-9_]*([eE][-+][0-9]+)?|\.[0-9][0-9_]*([eE][-+][0-9]+)?|[-+]?[0-9][0-9_]*(:[0-5]?[0-9])+\.[0-9_]*|[-+]?\.(inf|Inf|INF)|\.(nan|NaN|NAN))$`)},
	{"!!int", regexp.MustCompile(`^([-+]?0b[0-1_]+|[-+]?0[0-7_]+|[-+]?(0|[1-9][0-9_]*)|[-+]?0x[0-9a-fA-F_]+|[-+]?[1-9][0-9_]*(:[0-5]?[0-9])+)$`)},
	{"!!timestamp", regexp.MustCompile(`^([0-9]{4}-[0-9]{2}-[0-9]{2}|[0-9]{4}-[0-9]{1,2}-[0-9]{1,2}([Tt]|[ \t]+)[0-9]{1,2}:[0-9]{2}:[0-9]{2}(\.[0-9]*)?([ \t]*(Z|[-+][0-9]{1,2}(:[0-9]{2})?))?)$`)},
}

func unalias(node *yaml.Node) *yaml.Node {
	if node != nil && node.Kind == yaml.AliasNode {
		return node.Alias
	}
	return node
}

func yamlTag(node *yaml.Node) string {
	node = unalias(node)
	if node == nil {
		return "!!null"
	}
	if node.Kind != yaml.ScalarNode || node.Style != 0 {
		return node.ShortTag()
	}
	switch node.Value {
	case "", "~", "null", "Null", "NULL":
		return "!!null"
	case "<<":
		return "!!merge"
	case "=":
		return "!!value"
	}
	for _, rule := range yamlImplicitTags {
		if rule.pattern.MatchString(node.Value) {
			return rule.tag
		}
	}
	return "!!str"
}

func yamlString(node *yaml.Node) string {
	node = unalias(node)
	if node != nil && node.Kind == yaml.ScalarNode && yamlTag(node) == "!!str" {
		return node.Value
	}
	return ""
}

func yamlTruthy(node *yaml.Node) bool {
	node = unalias(node)
	switch yamlTag(node) {
	case "!!null":
		return false
	case "!!bool":
		switch strings.ToLower(node.Value) {
		case "no", "off", "false":
			return false
		}
	case "!!map", "!!seq", "!!set", "!!omap", "!!pairs":
		return len(node.Content) != 0
	case "!!binary":
		return strip(node.Value) != ""
	case "!!int":
		value := strings.TrimLeft(strings.ReplaceAll(node.Value, "_", ""), "+-")
		value = strings.TrimPrefix(strings.TrimPrefix(value, "0b"), "0x")
		return strings.Trim(value, "0:") != ""
	case "!!float":
		value := strings.ReplaceAll(node.Value, "_", "")
		if !strings.ContainsRune(value, ':') {
			number, err := strconv.ParseFloat(value, 64)
			return err != nil || number != 0
		}
		return strings.Trim(value, "+-0:.") != ""
	case "!!str":
		return node.Value != ""
	}
	return true
}
