// Package parser turns a food message or label photo into structured changes.
package parser

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"calcnt/internal/food"
)

const (
	agentText  = "calcnt-text"  // no tools except returning the result
	agentPhoto = "calcnt-photo" // may also read the photo

	photoDir  = "photos"
	agentsDir = ".agents/agents"

	dirMode  = 0o700
	fileMode = 0o600

	maxAttempts = 2 // the model sometimes answers in prose; ask once more
)

//go:embed agents/instructions.md
var instructions string

//go:embed agents/schema.json
var schema string

// Request is a message plus what the model needs to understand it.
type Request struct {
	Text    string
	Photo   []byte
	Entries []food.Entry // today's, oldest first
	Saved   []food.Saved // foods with a known label
	Pending *food.Pending
	ReplyTo []int64 // entry IDs the user replied to
}

// Answer says whether the message answered the open question.
type Answer string

const (
	AnswerNone Answer = "no_question"
	AnswerYes  Answer = "answered"
	AnswerNo   Answer = "not_answered"
)

type Result struct {
	Changes []food.Change `json:"changes"`
	Answer  Answer        `json:"answer"`
	Note    string        `json:"note"`
}

// Parser asks a model through the Antigravity CLI.
type Parser struct {
	agy agy
	dir string // private workspace: agent files and photos in flight
}

// Config locates the CLI and its data.
type Config struct {
	Binary  string // "agy"
	Home    string // where agy stores conversations
	Model   string
	WorkDir string
}

func New(cfg Config) (*Parser, error) {
	dir, err := filepath.Abs(cfg.WorkDir)
	if err != nil {
		return nil, err
	}

	// A crash can leave photos behind; start clean.
	if err := os.RemoveAll(filepath.Join(dir, photoDir)); err != nil {
		return nil, err
	}
	for _, d := range []string{photoDir, agentsDir} {
		if err := os.MkdirAll(filepath.Join(dir, d), dirMode); err != nil {
			return nil, err
		}
	}

	if err := writeAgents(filepath.Join(dir, agentsDir)); err != nil {
		return nil, err
	}

	return &Parser{agy: agy{binary: cfg.Binary, home: cfg.Home, model: cfg.Model, dir: dir}, dir: dir}, nil
}

// writeAgents installs two stripped-down agents. Dropping agy's default prompt
// and tools cuts a text message from ~14,000 input tokens to under 2,000.
func writeAgents(dir string) error {
	tools := map[string]string{
		agentText:  "finish",
		agentPhoto: "finish, read_file",
	}

	for name, list := range tools {
		header := fmt.Sprintf("---\nname: %s\ndescription: Food message to structured data.\n"+
			"excludeDefaultComponents: true\nmainAgent: true\nsubagent: false\n"+
			"commandExecutionPolicy: off\ntools: [%s]\n---\n\n", name, list)

		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(header+instructions), fileMode); err != nil {
			return err
		}
	}

	return nil
}

// Parse asks the model what the message means.
func (p *Parser) Parse(ctx context.Context, req Request) (Result, error) {
	agent, photo := agentText, ""

	if req.Photo != nil {
		path, err := p.savePhoto(req.Photo)
		if err != nil {
			return Result{}, err
		}
		defer removePhoto(path)

		agent, photo = agentPhoto, path
	}

	prompt, err := buildPrompt(req, photo)
	if err != nil {
		return Result{}, err
	}

	var raw json.RawMessage
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		raw, err = p.agy.run(ctx, agent, prompt, schema)
		if !errors.Is(err, errNoOutput) {
			break
		}
	}
	if err != nil {
		return Result{}, err
	}

	var res Result
	if err := json.Unmarshal(raw, &res); err != nil {
		return Result{}, fmt.Errorf("decode model output: %w", err)
	}

	return res, nil
}

func (p *Parser) savePhoto(photo []byte) (string, error) {
	f, err := os.CreateTemp(filepath.Join(p.dir, photoDir), "*.jpg")
	if err != nil {
		return "", err
	}

	_, err = f.Write(photo)
	if err := errors.Join(err, f.Close()); err != nil {
		removePhoto(f.Name())
		return "", err
	}

	return f.Name(), nil
}

func removePhoto(path string) {
	if err := os.Remove(path); err != nil {
		slog.Error("photo not deleted", "err", err)
	}
}

// promptEntry is how the model sees a logged entry.
type promptEntry struct {
	ID             int64   `json:"id"`
	Number         int     `json:"number"` // place in the list the user sees
	Name           string  `json:"name"`
	EatenGrams     float64 `json:"eaten_grams"`
	WholeGrams     float64 `json:"whole_grams"`
	Portion        float64 `json:"portion"`
	KcalPer100g    float64 `json:"kcal_per_100g"`
	ProteinPer100g float64 `json:"protein_per_100g"`
	Assumed        string  `json:"assumed,omitempty"`
}

// promptFood has no nutrition values: code copies them, not the model.
type promptFood struct {
	ID   int64  `json:"food_id"`
	Name string `json:"name"`
}

type promptQuestion struct {
	EarlierMessage string        `json:"earlier_message"`
	WaitingChanges []food.Change `json:"waiting_changes"`
}

type prompt struct {
	Entries  []promptEntry   `json:"todays_entries"`
	Saved    []promptFood    `json:"saved_foods,omitempty"`
	Question *promptQuestion `json:"open_question,omitempty"`
	ReplyTo  []int64         `json:"reply_to_entry_ids,omitempty"`
	Photo    string          `json:"photo_path,omitempty"`
	Message  string          `json:"message"`
}

func buildPrompt(req Request, photo string) (string, error) {
	p := prompt{Entries: []promptEntry{}, ReplyTo: req.ReplyTo, Photo: photo, Message: req.Text}

	for i, e := range req.Entries {
		p.Entries = append(p.Entries, promptEntry{
			ID: e.ID, Number: i + 1, Name: e.Name, EatenGrams: e.Grams(), WholeGrams: e.WholeGrams, Portion: e.Portion,
			KcalPer100g: e.KcalPer100g, ProteinPer100g: e.ProteinPer100g, Assumed: e.Assumed,
		})
	}
	for _, f := range req.Saved {
		p.Saved = append(p.Saved, promptFood{ID: f.ID, Name: f.Name})
	}
	if req.Pending != nil {
		p.Question = &promptQuestion{EarlierMessage: req.Pending.Text, WaitingChanges: req.Pending.Changes}
	}

	data, err := json.Marshal(p)
	if err != nil {
		return "", err
	}

	// agy attaches any file written as "@path". Escape it so chat text can't read files.
	data = bytes.ReplaceAll(data, []byte("@"), []byte(`\u0040`))

	return "Handle this food message:\n" + string(data), nil
}
