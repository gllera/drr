# srr external-ingest command for the small fixture (step-4 design §7.3).
# srr runs it as `sh "$FIXTURE_DIR/ingest.sh"`, in the run's ingest cache: the
# Request JSON arrives on stdin and the Result JSON leaves on stdout. It keys on
# the request's feed url and on $FIXTURE_ROUND, copies the media files into the
# working directory (an item's "#/<file>" marker uploads one), and prints
# items/<feed>-<round>.json, or an empty result when that file does not exist.
# With $FIXTURE_RECORD set it also saves the request as $FIXTURE_RECORD/<feed>.json.
req=$(cat)
case "$req" in
*'"url":"https://feeds.example.com/a"'*) name=a ;;
*'"url":"https://feeds.example.com/b"'*) name=b ;;
*'"url":"https://feeds.example.org/c"'*) name=c ;;
*)
	echo '{"items":[]}'
	exit 0
	;;
esac
if [ -n "${FIXTURE_RECORD:-}" ]; then
	printf '%s\n' "$req" >"$FIXTURE_RECORD/$name.json"
fi
dir=$(dirname "$0")
f="$dir/items/$name-${FIXTURE_ROUND:-0}.json"
if [ ! -f "$f" ]; then
	echo '{"items":[]}'
	exit 0
fi
# srr runs the feeds' commands concurrently in one directory: copy under a
# private name, then rename, so no feed ever reads a half-written file.
for m in "$dir"/media/*.png; do
	b=$(basename "$m")
	cp "$m" "./.$b.$$" && mv -f "./.$b.$$" "./$b"
done
cat "$f"
