"""Tests for release_notes.py: python3 -m unittest discover -s .github/scripts"""
import unittest

import release_notes as rn


class Level(unittest.TestCase):
    def test_patch_sections(self):
        self.assertEqual(rn.level("### Fixed\n\n- a\n\n### Security\n\n- b"), "patch")

    def test_nothing_written_is_a_patch(self):
        self.assertEqual(rn.level(""), "patch")

    def test_minor_sections(self):
        for heading in ("Added", "Changed", "Deprecated"):
            self.assertEqual(rn.level(f"### Fixed\n\n- a\n\n### {heading}\n\n- b"), "minor", heading)

    def test_major(self):
        self.assertEqual(rn.level("### Removed\n\n- a"), "major")
        self.assertEqual(rn.level("### Changed\n\n- **Breaking:** parse() returns a result"), "major")

    def test_an_unknown_heading_is_not_taken_as_a_patch(self):
        self.assertEqual(rn.level("### Improved\n\n- a"), "minor")


class Describe(unittest.TestCase):
    def test_plain_first_word_lowercased_and_stop_dropped(self):
        self.assertEqual(rn.describe("Excessive CPU usage in net/http."), "excessive CPU usage in net/http")

    def test_acronyms_and_identifiers_kept(self):
        self.assertEqual(rn.describe("HTTPS proxy pooled"), "HTTPS proxy pooled")
        self.assertEqual(rn.describe("ReverseProxy leaks"), "ReverseProxy leaks")

    def test_empty(self):
        self.assertEqual(rn.describe(None), "")


def osv(package, *fixed):
    return {"affected": [{"package": {"name": package},
                          "ranges": [{"events": [{"introduced": "0"}, *[{"fixed": f} for f in fixed]]}]}]}


class ClosingUpdate(unittest.TestCase):
    go = ("Go", "1.27.4", "1.27.5", "abc1234", "renovate[bot]", "Update dependencies (#36)")

    def test_go_update_reaching_the_fix(self):
        self.assertEqual(rn.closing_update(osv("stdlib", "1.27.5"), [self.go]), self.go)

    def test_fix_on_another_release_line_is_ignored(self):
        # GO-2026-7052 lists 1.26.12 and 1.27.5: only 1.27.5 is ours.
        self.assertEqual(rn.closing_update(osv("stdlib", "1.26.12", "1.27.5"), [self.go]), self.go)
        self.assertIsNone(rn.closing_update(osv("stdlib", "1.26.12"), [self.go]))

    def test_already_past_the_fix_is_not_the_update(self):
        self.assertIsNone(rn.closing_update(osv("stdlib", "1.27.3"), [self.go]))

    def test_module_with_v_prefix(self):
        update = ("golang.org/x/net", "v0.50.0", "v0.52.0", "def5678", "renovate[bot]", "Update golang.org/x/net (#40)")
        self.assertEqual(rn.closing_update(osv("golang.org/x/net", "0.51.0"), [update]), update)

    def test_other_package(self):
        self.assertIsNone(rn.closing_update(osv("golang.org/x/net", "0.51.0"), [self.go]))


class Advisories(unittest.TestCase):
    def test_line_without_a_known_update(self):
        refs = {}
        lines, named = rn.advisories("GO-2026-1", "", refs, fetch=lambda v: {"summary": "Excessive CPU usage."})
        self.assertEqual(lines, ["- [GO-2026-1]: excessive CPU usage → closed in this release."])
        self.assertEqual(named, set())
        self.assertEqual(refs["GO-2026-1"], "https://pkg.go.dev/vuln/GO-2026-1")

    def test_advisory_unavailable(self):
        lines, _ = rn.advisories("CVE-2026-9", "", {}, fetch=lambda v: {})
        self.assertEqual(lines, ["- [CVE-2026-9] → closed in this release."])

    def test_reference_to_a_pull_request_or_commit(self):
        refs = {}
        self.assertEqual(rn.reference("a" * 40, "Update dependencies (#36)", refs), "([#36])")
        self.assertEqual(rn.reference("e47ea620f5", "Update Go to 1.27.4", refs), "([e47ea62])")
        self.assertIn("/pull/36", refs["#36"])


class Distinct(unittest.TestCase):
    def test_a_cve_aliased_by_a_go_advisory_is_one_line(self):
        osvs = {"CVE-2026-97047": {}, "GO-2026-7052": {"aliases": ["CVE-2026-97047"]},
                "GO-2026-7037": {"aliases": ["CVE-2026-97048"]}, "CVE-2026-1": {}}
        self.assertEqual(rn.distinct(list(osvs), osvs), ["GO-2026-7052", "GO-2026-7037", "CVE-2026-1"])

    def test_go_kept_over_ghsa_when_they_name_each_other(self):
        osvs = {"GHSA-aaaa": {"aliases": ["CVE-1", "GO-1"]}, "GO-1": {"aliases": ["CVE-1", "GHSA-aaaa"]}}
        self.assertEqual(rn.distinct(list(osvs), osvs), ["GO-1"])

    def test_advisories_writes_one_line_for_both_names(self):
        osvs = {"GO-2026-7052": {"summary": "Excessive CPU usage", "aliases": ["CVE-2026-97047"]},
                "CVE-2026-97047": {}}
        lines, _ = rn.advisories("CVE-2026-97047 GO-2026-7052", "", {}, fetch=lambda v: osvs[v])
        self.assertEqual(lines, ["- [GO-2026-7052]: excessive CPU usage \u2192 closed in this release."])


class Unnamed(unittest.TestCase):
    def test_update_named_by_security_is_left_out(self):
        deps = ["Update Go to 1.27.5 by @r ([#36])", "Update modernc.org/sqlite to v1.64.0 by @r ([#36])"]
        self.assertEqual(rn.unnamed(deps, {("Go", "1.27.5")}), deps[1:])


class Section(unittest.TestCase):
    def test_security_ids_bring_their_links(self):
        import os
        import tempfile
        text = ("# Changelog\n\n## [Unreleased]\n\n## [1.1.3] - 2026-11-16\n\n### Security\n\n"
                "- [GO-2026-6859]: a crash in net/http → closed by updating Go to 1.27.4. ([e47ea62])\n\n"
                "## [1.1.2] - 2026-11-03\n\n- old\n\n"
                "[1.1.3]: https://github.com/x/y/compare/v1.1.2...v1.1.3\n"
                "[e47ea62]: https://github.com/x/y/commit/e47ea62\n"
                "[GO-2026-6859]: https://pkg.go.dev/vuln/GO-2026-6859\n")
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, "CHANGELOG.md")
            with open(path, "w") as f:
                f.write(text)
            old, rn.CHANGELOG = rn.CHANGELOG, path
            try:
                out = rn.section("v1.1.3")
            finally:
                rn.CHANGELOG = old
        self.assertIn("[GO-2026-6859]: https://pkg.go.dev/vuln/GO-2026-6859", out)
        self.assertIn("[e47ea62]: https://github.com/x/y/commit/e47ea62", out)
        self.assertNotIn("1.1.2", out.split("**Full Changelog**")[0])


if __name__ == "__main__":
    unittest.main()
