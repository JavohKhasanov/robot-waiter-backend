#!/bin/sh
# Backups of the database and the dish photos (TZ 11.2): every night at
# BACKUP_AT, kept BACKUP_KEEP_DAYS days in /backups, which compose binds to
# BACKUP_DIR on the host so the files can also be copied off the machine.
#
#   backup.sh daily              run forever, one backup a night
#   backup.sh now                one backup now
#   backup.sh restore FILE [URL] load db-*.dump into the database (or URL)
#   backup.sh restore-media FILE replace the photos with media-*.tar.gz
#
# Runs in the postgres image: pg_dump, pg_restore and busybox are there.
set -eu

DIR=/backups
MEDIA=/media
KEEP=${BACKUP_KEEP_DAYS:-30}
AT=${BACKUP_AT:-03:30}

backup() {
	stamp=$(date +%Y%m%d-%H%M%S)
	# Written under a dot name and renamed, so a half-written file is never
	# mistaken for a backup.
	pg_dump --format=custom --no-owner --file="$DIR/.db-$stamp.dump" "$DATABASE_URL"
	mv "$DIR/.db-$stamp.dump" "$DIR/db-$stamp.dump"
	tar -czf "$DIR/.media-$stamp.tar.gz" -C "$MEDIA" .
	mv "$DIR/.media-$stamp.tar.gz" "$DIR/media-$stamp.tar.gz"
	find "$DIR" -maxdepth 1 \( -name 'db-*.dump' -o -name 'media-*.tar.gz' \) -mtime +"$KEEP" -delete
	echo "backup $stamp: $(du -h "$DIR/db-$stamp.dump" | cut -f1) database, $(du -h "$DIR/media-$stamp.tar.gz" | cut -f1) photos"
}

case "${1:-daily}" in
now)
	backup
	;;
daily)
	echo "backups daily at $AT ($TZ), kept $KEEP days"
	while :; do
		now=$(date +%s)
		next=$(date -d "$AT" +%s)
		[ "$next" -gt "$now" ] || next=$((next + 86400))
		sleep $((next - now))
		backup || echo "backup failed" >&2
	done
	;;
restore)
	file=${2:?give a db-*.dump file name from the backups folder}
	url=${3:-$DATABASE_URL}
	# One transaction: a failed restore leaves the database as it was.
	pg_restore --clean --if-exists --no-owner --single-transaction --dbname="$url" "$DIR/$file"
	echo "restored $file"
	;;
restore-media)
	file=${2:?give a media-*.tar.gz file name from the backups folder}
	tar -tzf "$DIR/$file" >/dev/null # refuse a broken archive before deleting anything
	find "$MEDIA" -mindepth 1 -delete
	tar -xzf "$DIR/$file" -C "$MEDIA"
	echo "restored photos from $file"
	;;
*)
	echo "usage: backup.sh daily | now | restore FILE [URL] | restore-media FILE" >&2
	exit 2
	;;
esac
