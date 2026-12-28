"""Reconcile optional OpenPak announcement subscriptions. Dry run by default."""
import argparse
import copy
import json
import os
import time
import urllib.request

ORIGIN = "https://community.openpak.org"
GUILD = "1582520607717720065"
GROUPS = {
    "Emulators": {
        "Harbor": "Switch", "Quay": "Wii U", "Marina": "Wii",
        "Wharf": "Xbox 360", "Berth": "Xbox", "Pier": "PlayStation 3",
        "Azahar": "3DS", "melonDS": "DS",
    },
    "Community projects": {
        "Community Emulators": "News about the emulator collection",
        "OpenPak Community": "Community app updates",
        "OpenPak Companion": "Player companion updates",
        "OpenVerse": "OpenVerse updates",
        "eShop": "App updates on the OpenPak eShop",
    },
}


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def role_ids(guild):
    result = {}
    for role in guild["roles"]:
        name = role["name"]
        if not any(name in group for group in GROUPS.values()):
            continue
        if (name in result or role["permissions"] != "0" or role["hoist"]
                or role["mentionable"] or role.get("managed")):
            raise ValueError(f"Unexpected or ambiguous role: {name}")
        result[name] = role["id"]
    return result


def sections(original, ids):
    updated = copy.deepcopy(original)
    for title, roles in GROUPS.items():
        matches = [s for s in updated if s["content"] == title]
        if not matches:
            matches.append({"content": title, "roles": [], "required_role_ids": []})
            updated.append(matches[0])
        section = matches[0]
        if len(matches) != 1 or section.get("max_roles") or section.get("required_role_ids"):
            raise ValueError(f"Review restricted or duplicate section: {title}")
        for name, description in roles.items():
            existing = [s for s in updated if any(r["id"] == ids[name] for r in s["roles"])]
            if not existing:
                section["roles"].append({"id": ids[name], "description": description})
            elif existing != [section]:
                raise ValueError(f"Role already offered elsewhere: {name}")
    if len(updated) > 10:
        raise ValueError("Too many sections")
    return updated


def run(api, apply):
    guild = api()
    if guild["id"] != GUILD or guild["owner_id"] != os.environ["PAKKA_FLUXER_BOT_ID"]:
        raise ValueError("Expected the Pakka-owned OpenPak guild")
    original = guild["self_assignable_role_sections"]
    ids = role_ids(guild)
    missing = [n for group in GROUPS.values() for n in group if n not in ids]
    sections(original, {**ids, **{n: n for n in missing}})
    print("Missing roles:", ", ".join(missing) or "none")
    if not apply:
        return
    for name in missing:
        role = api("/roles", "POST", {"name": name, "permissions": "0", "hoist": False, "mentionable": False})
        ids[name] = role_ids({"roles": [role]})[name]
        time.sleep(1)
    latest = api()
    if latest["self_assignable_role_sections"] != original or role_ids(latest) != ids:
        raise ValueError("Concurrent change, review and retry")
    desired = sections(original, ids)
    if desired != original:
        payload = [{k: v for k, v in s.items() if v is not None} for s in desired]
        api("/self-assignable-roles", "PUT", {"sections": payload})
    after = api()
    actual = after["self_assignable_role_sections"]
    if (role_ids(after) != ids or actual[:len(original)] != desired[:len(original)]
            or sections(actual, ids) != actual):
        raise ValueError("Role verification failed")
    print("Verified", len(ids), "interests in", len(actual), "total sections")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--apply", action="store_true")
    args = parser.parse_args()
    if os.environ["PAKKA_FLUXER_ORIGIN"].rstrip("/") != ORIGIN or os.environ["PAKKA_FLUXER_GUILD"] != GUILD:
        raise ValueError("Unexpected Fluxer target")
    client = urllib.request.build_opener(NoRedirect())

    def api(path="", method="GET", body=None):
        req = urllib.request.Request(ORIGIN + "/api/v1/guilds/" + GUILD + path,
            method=method, data=json.dumps(body).encode() if body is not None else None,
            headers={"Authorization": "Bot " + os.environ["PAKKA_FLUXER_BOT_TOKEN"],
                     "Content-Type": "application/json", "User-Agent": "OpenPak Community Admin"})
        with client.open(req, timeout=15) as response:
            return json.loads(response.read() or "null")

    run(api, args.apply)


if __name__ == "__main__":
    main()
