import unittest

from saturation import check_clocks


class ClockTest(unittest.TestCase):
    def test_sleep_and_wall_adjustment_invalidate_run(self):
        for gap in (306, -30):
            report = {}
            with self.assertRaisesRegex(RuntimeError, "clock divergence"):
                check_clocks(report, (1000, 0), 1050 + gap, 50)
            self.assertEqual(report["clock_jump_s"], gap)

    def test_elapsed_time_alone_does_not_invalidate_run(self):
        report = {}
        check_clocks(report, (1000, 0), 1306.1, 306)
        self.assertEqual(report, {})
