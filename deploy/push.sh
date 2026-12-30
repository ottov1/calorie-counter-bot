#!/bin/sh
# Tests, builds and deploys the last commit. The bot is down for a few seconds;
# Telegram keeps messages until it is back.
#
#   deploy/push.sh [ssh-host]
#
# Never touches .env. If the new version doesn't start, the old one comes back.
set -eu

HOST=${1:-hel1}
APP=calcnt # folder in the remote home and name of the service

cd "$(dirname "$0")/.."

# A host may have its own RemoteCommand (e.g. tmux) in ~/.ssh/config.
remote() { ssh -T -o RemoteCommand=none -o RequestTTY=no "$HOST" "$@"; }

if [ -n "$(git status --porcelain)" ]; then
	echo "Commit your changes first." >&2
	exit 1
fi

go vet ./...
go test ./...

build=$(mktemp)
trap 'rm -f "$build"' EXIT
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$build" ./cmd/calcnt

# Upload everything before stopping the bot.
remote "cat > $APP/calcnt.new && chmod 700 $APP/calcnt.new" <"$build"
git archive HEAD | remote "mkdir -p $APP/src.new && tar -x -C $APP/src.new"

remote "APP=$APP sh -s" <<'REMOTE'
set -eu

KEEP_BACKUPS=10
START_TIMEOUT=20

unit=$HOME/.config/systemd/user/$APP.service
cd "$HOME/$APP"
backup=backups/$(date +%Y%m%d-%H%M%S)

# The bot logs "running" once Telegram accepted its token.
started() {
	i=0
	while [ $i -lt $START_TIMEOUT ]; do
		run=$(systemctl --user show -p InvocationID --value "$APP")
		if journalctl --user "_SYSTEMD_INVOCATION_ID=$run" -o cat --no-pager 2>/dev/null | grep -q 'INFO running'; then
			return 0
		fi
		sleep 1
		i=$((i + 1))
	done
	return 1
}

# Whatever goes wrong below, don't leave the bot stopped.
trap 'systemctl --user start "$APP"' EXIT
systemctl --user stop "$APP"

# After a clean stop the database is a single, complete file.
mkdir -p -m 700 "$backup"
cp -p calcnt data/calcnt.db "$unit" "$backup/"

mv calcnt.new calcnt
cp src.new/deploy/calcnt.service "$unit"
systemctl --user daemon-reload
systemctl --user start "$APP" || true

if ! started; then
	echo "New version did not start:" >&2
	journalctl --user -u "$APP" -n 5 -o cat --no-pager >&2

	systemctl --user stop "$APP"
	cp -p "$backup/calcnt" calcnt
	rm -f data/calcnt.db-wal data/calcnt.db-shm
	cp -p "$backup/calcnt.db" data/calcnt.db
	cp -p "$backup/$APP.service" "$unit"
	rm -r src.new
	systemctl --user daemon-reload
	systemctl --user start "$APP"

	started && echo "The old version is running again." >&2
	exit 1
fi

rm -rf src && mv src.new src
ls -d backups/* | head -n -$KEEP_BACKUPS | xargs -r rm -r
echo "Running. Backup: ~/$APP/$backup"
REMOTE
