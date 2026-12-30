package bot

import (
	"context"
	"strconv"
	"strings"

	"calcnt/internal/food"
	"calcnt/internal/telegram"
)

const (
	cmdStart    = "start"
	cmdHelp     = "help"
	cmdToday    = "today"
	cmdDelete   = "delete"
	cmdLabels   = "labels"
	cmdForget   = "forget"
	cmdUndo     = "undo"
	cmdWeight   = "weight"
	cmdTarget   = "target"
	cmdTimezone = "timezone"
)

// Commands is the bot's "/" menu.
func Commands() []telegram.Command {
	return []telegram.Command{
		{Name: cmdToday, Description: "Show today's food and totals"},
		{Name: cmdDelete, Description: "Remove entries by number, e.g. /delete 3"},
		{Name: cmdUndo, Description: "Remove the latest entry"},
		{Name: cmdLabels, Description: "Show remembered labels"},
		{Name: cmdForget, Description: "Forget labels by number, e.g. /forget 2"},
		{Name: cmdWeight, Description: "Show the weight trend, or save it: /weight 78.3"},
		{Name: cmdTarget, Description: "Set daily goals, e.g. /target 1800 100"},
		{Name: cmdTimezone, Description: "Set timezone, e.g. /timezone Europe/Stockholm"},
		{Name: cmdHelp, Description: "How this works"},
	}
}

// parseCommand splits "/target@mybot 1800 100" into "target" and its arguments.
func parseCommand(text string) (name string, args []string, ok bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return "", nil, false
	}

	name, _, _ = strings.Cut(strings.TrimPrefix(fields[0], "/"), "@")
	return strings.ToLower(name), fields[1:], true
}

func (b *Bot) onCommand(ctx context.Context, m telegram.Message, name string, args []string) {
	var text string
	var err error

	switch name {
	case cmdToday:
		text, err = b.today(ctx, m)
	case cmdDelete:
		text, err = b.delete(ctx, m, args)
	case cmdLabels:
		text, err = b.labels(ctx, m)
	case cmdForget:
		text, err = b.forget(ctx, m, args)
	case cmdUndo:
		text, err = b.undo(ctx, m)
	case cmdWeight:
		text, err = b.weight(ctx, m, args)
	case cmdTarget:
		text, err = b.target(ctx, m, args)
	case cmdTimezone:
		text, err = b.timezone(ctx, m, args)
	case cmdStart, cmdHelp:
		text = textHelp
	default:
		text = textUnknownCommand
	}

	if err != nil {
		b.fail(ctx, m.Chat.ID, err)
		return
	}

	b.send(ctx, m.Chat.ID, text)
}

func (b *Bot) today(ctx context.Context, m telegram.Message) (string, error) {
	day, err := b.tracker.Today(ctx, m.From.ID, m.SentAt())
	return dayText(day), err
}

// delete handles "/delete 3" and "/delete 3 5". Without numbers it shows the list.
func (b *Bot) delete(ctx context.Context, m telegram.Message, args []string) (string, error) {
	if len(args) == 0 {
		day, err := b.tracker.Today(ctx, m.From.ID, m.SentAt())
		return textDeleteUsage + "\n\n" + dayText(day), err
	}

	numbers, ok := parseNumbers(args)
	if !ok {
		return textDeleteUsage, nil
	}

	out, err := b.tracker.Delete(ctx, m.From.ID, refOf(m), m.SentAt(), numbers)
	return deletedText(out), err
}

// parseNumbers reads "3 5" and "3, 5".
func parseNumbers(args []string) (numbers []int, ok bool) {
	for _, arg := range args {
		n, err := strconv.Atoi(strings.Trim(arg, ",."))
		if err != nil {
			return nil, false
		}
		numbers = append(numbers, n)
	}

	return numbers, true
}

func (b *Bot) labels(ctx context.Context, m telegram.Message) (string, error) {
	labels, err := b.tracker.Labels(ctx, m.From.ID)
	return labelsText(labels), err
}

// forget handles "/forget 2" and "/forget 2 4". Without numbers it shows the list.
func (b *Bot) forget(ctx context.Context, m telegram.Message, args []string) (string, error) {
	if len(args) == 0 {
		list, err := b.labels(ctx, m)
		return textForgetUsage + "\n\n" + list, err
	}

	numbers, ok := parseNumbers(args)
	if !ok {
		return textForgetUsage, nil
	}

	gone, left, err := b.tracker.Forget(ctx, m.From.ID, refOf(m), numbers)
	return forgottenText(gone, left), err
}

func (b *Bot) undo(ctx context.Context, m telegram.Message) (string, error) {
	out, err := b.tracker.Undo(ctx, m.From.ID, refOf(m), m.SentAt())
	return outcomeText(out), err
}

// weight handles "/weight 78.3", "/weight 78,3 kg" and "/weight" for the trend.
func (b *Bot) weight(ctx context.Context, m telegram.Message, args []string) (string, error) {
	if len(args) == 0 {
		trend, err := b.tracker.Trend(ctx, m.From.ID, m.SentAt())
		return trendText(trend), err
	}

	value := strings.TrimSuffix(strings.ToLower(strings.Join(args, "")), "kg")
	kg, err := strconv.ParseFloat(strings.Replace(value, ",", ".", 1), 64)
	if err != nil {
		return textWeightUsage, nil
	}

	return weightText(kg), b.tracker.SetWeight(ctx, m.From.ID, kg, m.SentAt())
}

func (b *Bot) target(ctx context.Context, m telegram.Message, args []string) (string, error) {
	if len(args) != 2 {
		return textTargetUsage, nil
	}

	kcal, kcalErr := strconv.ParseFloat(args[0], 64)
	protein, proteinErr := strconv.ParseFloat(args[1], 64)
	if kcalErr != nil || proteinErr != nil {
		return textTargetUsage, nil
	}

	day, err := b.tracker.SetTargets(ctx, m.From.ID, food.Targets{Kcal: kcal, Protein: protein}, m.SentAt())
	return summaryText(day), err
}

func (b *Bot) timezone(ctx context.Context, m telegram.Message, args []string) (string, error) {
	if len(args) != 1 {
		return textTimezoneUsage, nil
	}

	return "Timezone set to " + args[0] + ".", b.tracker.SetTimezone(ctx, m.From.ID, args[0])
}
