package inputs

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

type AgentProfile struct {
	Model  string
	Effort string
}

type Profile struct {
	Complexity       string
	Planning, Review *AgentProfile
	Coding, Text     AgentProfile
}

var defaultAliases = map[string]string{"luna": "gpt-6-luna", "sol": "gpt-6.1-sol", "astra": "gpt-6-astra"}

func agent(model, effort string) map[string]any {
	return map[string]any{"model": model, "effort": effort}
}

var defaultText = agent("luna", "low")
var defaultProfiles = map[string]map[string]any{
	"trivial": {"planning": nil, "coding": agent("luna", "low"), "review": nil},
	"simple":  {"planning": nil, "coding": agent("luna", "medium"), "review": agent("sol", "low")},
	"medium":  {"planning": agent("sol", "medium"), "coding": agent("sol", "medium"), "review": agent("astra", "low")},
	"complex": {"planning": agent("astra", "high"), "coding": agent("sol", "high"), "review": agent("astra", "medium")},
}

func sortedKeys(values map[string]any) []string { return slices.Sorted(maps.Keys(values)) }

func (config Config) aliases() (map[string]string, error) {
	custom, ok := withDefault(config.raw, "models", map[string]any{}).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("models: объект с именами моделей.")
	}
	aliases := maps.Clone(defaultAliases)
	for name, value := range custom {
		model, ok := value.(string)
		if !ok || strip(model) == "" {
			return nil, fmt.Errorf("models: объект с именами моделей.")
		}
		aliases[name] = model
	}
	return aliases, nil
}

func resolveAgent(value any, field string, aliases map[string]string) (AgentProfile, error) {
	raw, ok := value.(map[string]any)
	if !ok {
		return AgentProfile{}, fmt.Errorf("%s: нужен объект с полями model и effort.", field)
	}
	for key := range raw {
		if key != "model" && key != "effort" {
			return AgentProfile{}, fmt.Errorf("%s: нужен объект с полями model и effort.", field)
		}
	}
	model, _ := raw["model"].(string)
	if strip(model) == "" {
		return AgentProfile{}, fmt.Errorf("%s.model: нужна непустая строка.", field)
	}
	effort, _ := raw["effort"].(string)
	if !slices.Contains([]string{"low", "medium", "high", "xhigh", "max", "ultra"}, effort) {
		return AgentProfile{}, fmt.Errorf("%s.effort: нужна допустимая глубина рассуждений.", field)
	}
	if alias, present := aliases[model]; present {
		model = alias
	}
	return AgentProfile{model, effort}, nil
}

func (config Config) ResolveProfile(card Card) (Profile, error) {
	complexity := strings.ToLower(strip(card.Complexity))
	defaults := defaultProfiles[complexity]
	if defaults == nil {
		return Profile{}, fmt.Errorf("Карточке нужно поле complexity: trivial, simple, medium или complex.")
	}
	aliases, err := config.aliases()
	if err != nil {
		return Profile{}, err
	}
	agents, _ := config.raw["agents"].(map[string]any)
	overrides, ok := withDefault(config.raw, "complexity_profiles", map[string]any{}).(map[string]any)
	if !ok {
		return Profile{}, fmt.Errorf("complexity_profiles: объект с известными сложностями.")
	}
	for key, value := range overrides {
		if _, ok := value.(map[string]any); !ok || defaultProfiles[key] == nil {
			return Profile{}, fmt.Errorf("complexity_profiles: объект с известными сложностями.")
		}
	}
	chosen, _ := overrides[complexity].(map[string]any)
	for key := range chosen {
		if _, present := defaults[key]; !present {
			return Profile{}, fmt.Errorf("complexity_profiles: неизвестный этап.")
		}
	}
	result := Profile{Complexity: complexity}
	for _, stage := range []string{"planning", "coding", "review"} {
		value := defaults[stage]
		if value != nil {
			value = withDefault(agents, stage, value)
		}
		value = withDefault(chosen, stage, value)
		if value == nil {
			if stage == "coding" {
				return Profile{}, fmt.Errorf("Этап coding пропускать нельзя.")
			}
			continue
		}
		agent, err := resolveAgent(value, stage, aliases)
		if err != nil {
			return Profile{}, err
		}
		switch stage {
		case "planning":
			result.Planning = &agent
		case "coding":
			result.Coding = agent
		case "review":
			result.Review = &agent
		}
	}
	result.Text, err = resolveAgent(withDefault(agents, "text", defaultText), "agents.text", aliases)
	return result, err
}

// LegacyTextProfile restores the text role used before explicit role profiles.
func (config Config) LegacyTextProfile() (AgentProfile, error) {
	aliases, err := config.aliases()
	if err != nil {
		return AgentProfile{}, err
	}
	return resolveAgent(defaultText, "text", aliases)
}

func (config Config) ResolveReviewProfile() (AgentProfile, error) {
	agents, _ := config.raw["agents"].(map[string]any)
	value := withDefault(config.raw, "review_profile", withDefault(agents, "review", defaultProfiles["medium"]["review"]))
	if value == nil {
		return AgentProfile{}, fmt.Errorf("review_profile нельзя отключить.")
	}
	aliases, err := config.aliases()
	if err != nil {
		return AgentProfile{}, err
	}
	return resolveAgent(value, "review_profile", aliases)
}
