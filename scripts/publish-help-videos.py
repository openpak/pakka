"""Publish the official multilingual help guide catalogue to Community as Pakka."""
import argparse
import json
import os
from pathlib import Path
import re
import time

import requests

API = "https://community.openpak.org/api/v1"
GUILD = "1582520607717720065"
PAKKA = "1582532041214263297"
FORUM = "1587110978913304576"
LANGS = dict(en="English", es="Español", pt="Português", fr="Français",
             de="Deutsch", it="Italiano", ja="日本語", ko="한국어", pl="Polski", nl="Nederlands")
CATALOG = Path(__file__).resolve().parents[1] / "internal/helpforum/catalog_data.json"
UA = {"User-Agent": "OpenPak Community (https://openpak.org, 1.0)"}


def api(path, files=None):
    headers = dict(UA, Authorization="Bot " + os.environ["PAKKA_FLUXER_BOT_TOKEN"].removeprefix("Bot "))
    res = requests.request("POST" if files else "GET", API + path, headers=headers,
                           files=files, allow_redirects=False, timeout=100)
    if res.status_code not in (200, 201):
        raise SystemExit(f"Community returned {res.status_code}. Check the forum before retrying.")
    return res.json()


def video(slug, lang):
    return f"https://openpak.org/media/guides/videos/{lang}/{slug}.mp4"


def publish(item, apply):
    slug = item["guide_slug"]
    if not re.fullmatch(r"[a-z0-9-]+", slug):
        raise ValueError("Invalid guide slug")
    title = item["locales"]["en"]["title"]
    links = " · ".join(f"[{label}](<{video(slug, lang)}>)" for lang, label in LANGS.items())
    content = f"**{title}**\n\nWatch in your language\n{links}"
    filename = slug + ".mp4"
    if not apply:
        print("Would publish", slug)
        return
    res = requests.get(video(slug, "en"), headers=UA, timeout=90, allow_redirects=False)
    if (res.status_code != 200 or res.headers.get("Content-Type") != "video/mp4"
            or res.content[4:8] != b"ftyp" or len(res.content) != int(res.headers["Content-Length"])):
        raise SystemExit("Media check failed for " + slug)
    payload = {"name": title, "auto_archive_duration": 10080, "message": {
        "content": content, "allowed_mentions": {"parse": []},
        "attachments": [{"id": "0", "filename": filename, "title": filename}]}}
    thread = api(f"/channels/{FORUM}/threads", {
        "payload_json": (None, json.dumps(payload)),
        "files[0]": (filename, res.content, "video/mp4")})
    if thread["parent_id"] != FORUM or thread["owner_id"] != PAKKA:
        raise SystemExit("Unexpected thread")
    tid = thread["id"]
    msg = api(f"/channels/{tid}/messages/{tid}")
    if (msg["author"]["id"] != PAKKA or msg["content"] != content or
            msg["attachments"][0].get("content_type") != "video/mp4" or
            msg["attachments"][0].get("filename") != filename or
            not msg["attachments"][0].get("duration")):
        raise SystemExit("Starter verification failed for " + slug)
    print("Verified", slug)
    time.sleep(2)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--publish", action="store_true")
    args = parser.parse_args()
    me = api("/users/@me")
    channel = api("/channels/" + FORUM)
    if (me["id"] != PAKKA or not me.get("bot") or channel["guild_id"] != GUILD
            or channel["type"] != 16 or channel["name"] != "🎬・help-videos"):
        raise SystemExit("Wrong bot or destination")
    active = api(f"/guilds/{GUILD}/threads/active")
    archive = api(f"/channels/{FORUM}/threads/archived/public?limit=100")
    if archive.get("has_more") or active.get("has_more"):
        raise SystemExit("Incomplete thread inventory")
    existing = {t["name"] for t in active["threads"] + archive["threads"]
                if t["parent_id"] == FORUM and t["owner_id"] == PAKKA}
    for item in reversed(json.loads(CATALOG.read_text())):
        if item["guide_slug"] and item["locales"]["en"]["title"] not in existing:
            publish(item, args.publish)


if __name__ == "__main__":
    main()
