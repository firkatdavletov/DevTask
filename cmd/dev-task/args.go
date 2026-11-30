package main

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

const usage = `usage: dev-task [-h] [--base BASE] [--config CONFIG] [--project PROJECT]
                [--local-only] [--continue-pr] [--rerun] [--skip-review]
                [--skip-planning]
                {run,publish,report,review} card
`

const help = usage + `
Project-independent Codex task orchestration. Python 3.10+.

positional arguments:
  {run,publish,report,review}
  card                  Путь к карточке задачи, идентификатор для run (поиск в
                        tasks_root) или удалённая ветка для review

options:
  -h, --help            show this help message and exit
  --base BASE           Базовая удалённая ветка для review
  --config CONFIG       JSON конфигурация (по умолчанию .dev-task/config.json
                        проекта)
  --project PROJECT     Каталог проекта (по умолчанию cwd)
  --local-only          Выполнить реализацию и проверки без commit/push/PR
  --continue-pr         Начать доработку опубликованного Draft PR в той же
                        ветке
  --rerun               Повторно запустить Codex до создания коммита, сохранив
                        diff
  --skip-review         Пропустить review в текущем цикле run
  --skip-planning       Пропустить planning в текущем цикле run
`

type arguments struct {
	command, card, base string
	config, project     *string
	localOnly           bool
	continuePR          bool
	rerun               bool
	skipReview          bool
	skipPlanning        bool
}

type argumentError string

func (e argumentError) Error() string { return string(e) }

type option struct {
	name     string
	value    string
	explicit bool
}

var negativeNumber = regexp.MustCompile(`^-(?:\d+|\d*\.\d+)$`)

func findOption(arg string, names []string) (option, error) {
	if len(arg) <= 1 || arg[0] != '-' {
		return option{}, nil
	}
	name, value, explicit := strings.Cut(arg, "=")
	for _, known := range names {
		if name == known {
			return option{name, value, explicit}, nil
		}
	}
	if strings.HasPrefix(name, "--") {
		var matches []string
		for _, known := range names {
			if strings.HasPrefix(known, name) {
				matches = append(matches, known)
			}
		}
		switch len(matches) {
		case 1:
			return option{matches[0], value, explicit}, nil
		case 0:
		default:
			return option{}, argumentError(fmt.Sprintf("ambiguous option: %s could match %s", arg, strings.Join(matches, ", ")))
		}
	} else if strings.HasPrefix(arg, "-h") {
		tail := strings.TrimLeft(arg[2:], "h")
		if value, found := strings.CutPrefix(tail, "="); found {
			return option{"-h", value, true}, nil
		}
		return option{"-h", tail, strings.HasPrefix(tail, "-")}, nil
	}
	if negativeNumber.MatchString(arg) || strings.Contains(arg, " ") {
		return option{}, nil
	}
	return option{name: arg}, nil
}

func parseArgs(argv []string) (args arguments, showHelp bool, err error) {
	values := map[string]func(string){
		"--base":    func(v string) { args.base = v },
		"--config":  func(v string) { args.config = &v },
		"--project": func(v string) { args.project = &v },
	}
	flags := map[string]*bool{
		"--local-only": &args.localOnly, "--continue-pr": &args.continuePR, "--rerun": &args.rerun,
		"--skip-review": &args.skipReview, "--skip-planning": &args.skipPlanning,
	}
	names := []string{"-h", "--help", "--base", "--config", "--project",
		"--local-only", "--continue-pr", "--rerun", "--skip-review", "--skip-planning"}

	options := make([]option, len(argv))
	optionErrors := make([]error, len(argv))
	delimiter := len(argv)
	for i, arg := range argv {
		if arg == "--" {
			delimiter = i
			break
		}
		options[i], optionErrors[i] = findOption(arg, names)
	}

	var extras []string
	positional := 0
	for i := 0; i < len(argv); i++ {
		if i == delimiter {
			continue
		}
		if optionErrors[i] != nil {
			return args, false, optionErrors[i]
		}
		opt := options[i]
		switch {
		case opt.name == "":
			switch positional {
			case 0:
				switch argv[i] {
				case "run", "publish", "report", "review":
					args.command = argv[i]
				default:
					return args, false, argumentError("argument command: invalid choice: " + pythonQuote(argv[i]) + " (choose from run, publish, report, review)")
				}
			case 1:
				args.card = argv[i]
			default:
				extras = append(extras, argv[i])
			}
			positional++
		case values[opt.name] != nil:
			if !opt.explicit {
				if i+1 == len(argv) || i+1 == delimiter || options[i+1].name != "" || optionErrors[i+1] != nil {
					return args, false, argumentError("argument " + opt.name + ": expected one argument")
				}
				i++
				opt.value = argv[i]
			}
			values[opt.name](opt.value)
		case opt.name == "-h" || opt.name == "--help" || flags[opt.name] != nil:
			if opt.explicit {
				label := opt.name
				if label == "-h" || label == "--help" {
					label = "-h/--help"
				}
				return args, false, argumentError("argument " + label + ": ignored explicit argument " + pythonQuote(opt.value))
			}
			if flags[opt.name] == nil {
				return args, true, nil
			}
			*flags[opt.name] = true
		default:
			extras = append(extras, argv[i])
		}
	}

	if positional < 2 {
		missing := "card"
		if positional == 0 {
			missing = "command, card"
		}
		return args, false, argumentError("the following arguments are required: " + missing)
	}
	if len(extras) != 0 {
		return args, false, argumentError("unrecognized arguments: " + strings.Join(extras, " "))
	}
	return args, false, args.validate()
}

func (args arguments) validate() error {
	runFlags := args.localOnly || args.continuePR || args.rerun || args.skipReview || args.skipPlanning
	switch {
	case args.command == "review" && args.base == "":
		return argumentError("review требует --base")
	case args.command != "review" && args.base != "":
		return argumentError("--base относится к review")
	case args.command == "review" && runFlags:
		return argumentError("Флаги run несовместимы с review")
	case args.command != "run" && runFlags:
		return fmt.Errorf("Флаги --local-only/--rerun/--continue-pr/--skip-review/--skip-planning относятся к run.")
	case args.continuePR && args.rerun:
		return fmt.Errorf("--continue-pr несовместим с --rerun.")
	}
	return nil
}

func pythonQuote(value string) string {
	quote := '\''
	if strings.ContainsRune(value, '\'') && !strings.ContainsRune(value, '"') {
		quote = '"'
	}
	var out strings.Builder
	out.WriteRune(quote)
	for _, r := range value {
		switch {
		case r == quote || r == '\\':
			out.WriteByte('\\')
			out.WriteRune(r)
		case r == '\n':
			out.WriteString(`\n`)
		case r == '\r':
			out.WriteString(`\r`)
		case r == '\t':
			out.WriteString(`\t`)
		case r == ' ' || unicode.IsPrint(r) && !unicode.IsSpace(r):
			out.WriteRune(r)
		case r <= 0xff:
			fmt.Fprintf(&out, `\x%02x`, r)
		case r <= 0xffff:
			fmt.Fprintf(&out, `\u%04x`, r)
		default:
			fmt.Fprintf(&out, `\U%08x`, r)
		}
	}
	out.WriteRune(quote)
	return out.String()
}
