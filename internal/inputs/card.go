package inputs

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/firkatdavletov/DevTask/internal/storage"
)

var issuePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

type Card struct {
	Path, Text, Issue, Base, Title, Complexity, Jira string
}

func ResolveCardPath(cwd, selector string, byIssue bool, config Config) (string, error) {
	if byIssue && IsIssue(selector) {
		if config.TasksRoot == "" {
			return "", fmt.Errorf("Укажите tasks_root в конфигурации для запуска задачи по идентификатору.")
		}
		selector = config.TasksRoot + "/" + selector + "/task.md"
		if !storage.IsFile(selector) {
			return "", fmt.Errorf("Карточка задачи не найдена: %s", selector)
		}
	}
	return storage.ResolvePath(selector, cwd)
}

func ReadCard(path string) (Card, error) {
	text, err := readText(path)
	if err != nil {
		return Card{}, err
	}
	card, err := parseCard(text)
	card.Path = path
	return card, err
}

func IsIssue(value string) bool { return issuePattern.MatchString(value) }

// Split on the same boundaries as Python str.splitlines, retaining the content
// (including line breaks) provided to YAML and the workflow.
var lineEnd = regexp.MustCompile(`[\n\r\v\f\x1c\x1d\x1e\x{85}\x{2028}\x{2029}]`)

func parseCard(text string) (Card, error) {
	breaks := lineEnd.FindAllStringIndex(text, -1)
	first := len(text)
	if len(breaks) != 0 {
		first = breaks[0][1]
	}
	if strip(text[:first]) != "---" {
		return Card{}, fmt.Errorf("Карточка должна начинаться с YAML-блока ---.")
	}
	start, end, body := first, -1, len(text)
	for _, boundary := range breaks[min(1, len(breaks)):] {
		if strip(text[start:boundary[1]]) == "---" {
			end, body = start, boundary[1]
			break
		}
		start = boundary[1]
	}
	if end < 0 && start < len(text) && strip(text[start:]) == "---" {
		end = start
	}
	if end < 0 || end < first {
		return Card{}, fmt.Errorf("Не найден конец YAML-блока.")
	}
	fields, err := yamlFields(text[first:end])
	if err != nil {
		return Card{}, err
	}
	card := Card{Text: text, Complexity: yamlString(fields["complexity"]), Jira: yamlString(fields["jira"])}
	for _, field := range []struct {
		key  string
		dest *string
	}{{"issue", &card.Issue}, {"base", &card.Base}, {"title", &card.Title}} {
		*field.dest = yamlString(fields[field.key])
		if strip(*field.dest) == "" {
			return Card{}, fmt.Errorf("Нужно строковое поле %s.", field.key)
		}
	}
	switch {
	case !IsIssue(card.Issue):
		return Card{}, fmt.Errorf("issue: идентификатор из латинских букв, цифр, дефисов и подчёркиваний.")
	case card.Base == "feature/"+card.Issue:
		return Card{}, fmt.Errorf("Рабочая и целевая ветки должны отличаться.")
	case strings.ContainsAny(card.Title, "\n\r"):
		return Card{}, fmt.Errorf("Заголовок должен быть однострочным.")
	case strip(text[body:]) == "":
		return Card{}, fmt.Errorf("Описание задачи пустое.")
	case yamlTag(fields["jira"]) != "!!str" && yamlTruthy(fields["jira"]):
		return Card{}, fmt.Errorf("jira должна быть строкой.")
	}
	return card, nil
}

func yamlFields(text string) (map[string]*yaml.Node, error) {
	decoder := yaml.NewDecoder(strings.NewReader(text))
	var doc yaml.Node
	err := decoder.Decode(&doc)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(doc.Content) != 1 {
		return nil, fmt.Errorf("Метаданные должны быть YAML-объектом.")
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("yaml: expected a single document")
	}
	root := doc.Content[0]
	if err := validateYAML(root, make(map[string]bool)); err != nil {
		return nil, err
	}
	if root.Kind != yaml.MappingNode || yamlTag(root) != "!!map" {
		return nil, fmt.Errorf("Метаданные должны быть YAML-объектом.")
	}
	return yamlMapping(root, make(map[*yaml.Node]map[string]*yaml.Node))
}

func yamlMapping(node *yaml.Node, seen map[*yaml.Node]map[string]*yaml.Node) (map[string]*yaml.Node, error) {
	node = unalias(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("yaml: invalid mapping merge")
	}
	if fields, present := seen[node]; present {
		if fields == nil {
			return nil, fmt.Errorf("yaml: recursive mapping merge")
		}
		return fields, nil
	}
	seen[node] = nil
	fields := make(map[string]*yaml.Node)
	// Entries defined directly always win. In a merge sequence, earlier
	// mappings take precedence. Repeated ordinary keys use the last value.
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if yamlTag(key) != "!!merge" {
			continue
		}
		value = unalias(value)
		sources := []*yaml.Node{value}
		if value != nil && value.Kind == yaml.SequenceNode {
			sources = value.Content
		}
		for i := len(sources) - 1; i >= 0; i-- {
			merged, err := yamlMapping(sources[i], seen)
			if err != nil {
				return nil, err
			}
			for key, value := range merged {
				fields[key] = value
			}
		}
	}
	for i := 0; i < len(node.Content); i += 2 {
		key := unalias(node.Content[i])
		if yamlTag(key) == "!!str" || yamlTag(key) == "!!value" {
			fields[key.Value] = node.Content[i+1]
		}
	}
	seen[node] = fields
	return fields, nil
}

func validateYAML(node *yaml.Node, anchors map[string]bool) error {
	if node.Kind == yaml.AliasNode {
		return nil
	}
	if node.Anchor != "" {
		if anchors[node.Anchor] {
			return fmt.Errorf("yaml: duplicate anchor %q", node.Anchor)
		}
		anchors[node.Anchor] = true
	}
	tag := yamlTag(node)
	switch tag {
	case "!!map", "!!seq", "!!set", "!!omap", "!!pairs", "!!binary", "!!str", "!!bool", "!!int",
		"!!float", "!!timestamp", "!!null", "!!merge", "!!value":
	default:
		return fmt.Errorf("yaml: unsupported tag %s", tag)
	}
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 0 {
			key := unalias(child)
			if key != nil && (key.Kind == yaml.MappingNode || key.Kind == yaml.SequenceNode) {
				return fmt.Errorf("yaml: found unhashable key")
			}
		}
		if err := validateYAML(child, anchors); err != nil {
			return err
		}
	}
	return nil
}
