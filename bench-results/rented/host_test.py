"""Tests who gets which CPUs (host.py) on hosts whose CPUs are not numbered
from 0 without a gap: python3 -B bench-results/rented/host_test.py
"""

import os
import tempfile
import unittest

import host


def epyc_9654(cpus):
    """The kernel's lists for cpus on a host with 96 cores and 192 CPUs: CPU
    c + 96 is the other thread of core c, and 8 cores share an L3 cache."""
    root = tempfile.TemporaryDirectory()
    for c in cpus:
        core, first = c % 96, c % 96 // 8 * 8
        for name, text in (
            ("topology/thread_siblings_list", f"{core},{core + 96}"),
            ("cache/index3/shared_cpu_list", f"{first}-{first + 7},{first + 96}-{first + 103}"),
        ):
            path = os.path.join(root.name, f"cpu{c}", name)
            os.makedirs(os.path.dirname(path))
            with open(path, "w") as f:
                f.write(text + "\n")
    return root


class Split(unittest.TestCase):
    def split(self, *cpus):
        with epyc_9654(cpus) as host.CPU_DIR:
            place = host.places(cpus)
            lay = host.split(place)
            self.outside = host.siblings(lay["cpus"])
        core = {c: p[1] for c, p in place.items()}
        self.assertEqual(sorted(lay["engine"] + lay["loadgen"]), sorted(lay["cpus"]))
        self.assertEqual(len(lay["engine"]), len(lay["loadgen"]))
        self.assertFalse({core[c] for c in lay["engine"]} & {core[c] for c in lay["loadgen"]}, "a core has CPUs of both")
        self.assertNotEqual(core[lay["matcher"][0]], core[lay["drainer"][0]])
        return lay

    def test_four_cores_in_four_caches(self):
        lay = self.split(31, 32, 47, 89, 127, 128, 143, 185)
        self.assertEqual(lay["engine"], [31, 127, 32, 128])
        self.assertEqual(lay["loadgen"], [47, 143, 89, 185])
        self.assertEqual((lay["matcher"], lay["drainer"], lay["caches"]), ([31], [32], "two"))
        self.assertEqual(self.outside, [])

    def test_whole_cores_come_before_single_threads(self):
        lay = self.split(3, 10, 106, 11, 107, 20, 116, 40)
        self.assertEqual(lay["engine"], [10, 106, 11, 107])
        self.assertEqual(lay["loadgen"], [20, 116, 3, 40])
        self.assertEqual((lay["matcher"], lay["drainer"], lay["caches"]), ([10], [11], "one"))
        self.assertEqual(self.outside, [99, 136])

    def test_two_cores_of_one_cache_after_the_first(self):
        lay = self.split(1, 97, 9, 105, 10, 106, 30, 126)
        self.assertEqual((lay["matcher"], lay["drainer"], lay["caches"]), ([9], [10], "one"))

    def test_single_threads_only(self):
        lay = self.split(0, 1, 2, 3, 100, 101, 102, 103)
        self.assertEqual(lay["engine"], [0, 1, 2, 3])
        self.assertEqual(self.outside, [4, 5, 6, 7, 96, 97, 98, 99])

    def test_at_most_eight(self):
        self.assertEqual(len(self.split(*range(192))["cpus"]), 8)


if __name__ == "__main__":
    unittest.main()
