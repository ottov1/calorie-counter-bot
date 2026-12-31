# calcnt

Telegram bot that tracks calories, protein and weight from text and photos.

```
Telegram -> bot -> tracker -> parser (agy, Gemini)
                          \-> store  (SQLite)
```

## Run

1. Install `agy` and sign in: `agy login`
2. `cp .env.example .env` and add the token from @BotFather
3. `deploy/run.sh`, or to survive logout: `nohup deploy/run.sh >> calcnt.log 2>&1 &`
4. Message the bot, put the ID it replies with in `ALLOWED_USERS`, restart

Run one copy per token; Telegram refuses a second one.

## Develop

Use a second bot from @BotFather in the local `.env`, so the live one keeps running.

1. Edit, `go test ./...`, then try it with `deploy/run.sh`
2. Commit
3. `deploy/push.sh [ssh-host]` updates the service. It backs up the database first and returns to the old version if the new one doesn't start.

## Move to another machine

Stop the bot, copy `.env` and `data/`, build, start.
For Linux: `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./cmd/calcnt`

Service files are in `deploy/`. Adjust the paths first.

## Good to know

- A day starts at 02:00 in the user's timezone. Corrections only reach the current day.
- Photos go to Google through `agy`. The local copies are deleted after each message, including the one `agy conversations clean` leaves behind.
- Label values are remembered by name, per user. The newest photo wins. Deleting the food keeps the label; `/forget 2` removes label 2 of the `/labels` list.
- `/delete 3` removes entry 3 of the `/today` list. `change 3 to 100 grams` edits it. Numbers shift after a delete.
- `weight 78.3 kg` saves the day's weight, the last one wins. `/weight` shows the trend and, after two weeks, estimates the daily burn: food eaten minus weight change × 7700 kcal/kg.
- `/undo` removes the latest entry; it does not revert a correction.

## Test

```
go test ./...
LIVE=1 go test ./internal/parser -run Live -parallel 6   # real model, uses quota
```
