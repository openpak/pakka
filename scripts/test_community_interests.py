import os
import unittest
from unittest.mock import patch

from community_interests import GUILD, GROUPS, run, role_ids


class InterestsTest(unittest.TestCase):
    @patch.dict(os.environ, {"PAKKA_FLUXER_BOT_ID": "owner"})
    @patch("community_interests.time.sleep", return_value=None)
    def test_apply_twice(self, sleep):
        original = {"content": "Existing", "id": "123", "max_roles": 1,
                    "roles": [{"id": "321", "description": "Original"}]}
        guild = {"id": GUILD, "owner_id": "owner", "roles": [],
                 "self_assignable_role_sections": [original]}
        writes = []

        def api(path="", method="GET", body=None):
            if method == "GET":
                return guild
            writes.append(method)
            if method == "POST":
                role = dict(body, id=str(len(writes)))
                guild["roles"].append(role)
                return role
            self.assertEqual(path, "/self-assignable-roles")
            guild["self_assignable_role_sections"] = body["sections"]

        run(api, False)
        self.assertFalse(writes)
        run(api, True)
        run(api, True)
        self.assertEqual(writes, ["POST"] * sum(map(len, GROUPS.values())) + ["PUT"])
        self.assertEqual(guild["self_assignable_role_sections"][0], original)

    def test_no_privileged_or_ambiguous_interests(self):
        role = dict(name="Harbor", id="1", permissions="0", hoist=False, mentionable=False)
        for roles in [[role, role], [dict(role, permissions="8")], [dict(role, mentionable=True)]]:
            with self.assertRaises(ValueError):
                role_ids({"roles": roles})
