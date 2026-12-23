# Self-trade prevention, before and after (D095)

Before is v0.2.1, commit 737ed0f, and after is c2091cb. Both ran on one cloud
VM: Intel Xeon 2.10 GHz, 4 vCPUs, Linux 6.18, ext4, Go 1.27.5.

## The core, over random link layouts

One program held the book of both commits and applied the flow of
`BenchmarkApply`, 65,536 commands on an empty book, with each in turn, 50
times. It was linked 12 times with another `-randlayout`, as where the linker
puts the code moves the time by 1 to 3%. `layouts/N.txt` has for each link the
median time of a command in ns and the median of its ratio to before. The table
has the means over the links, with 95% bootstrap intervals.

| Flow | Before | After | Change |
|---|---|---|---|
| sd=5, no owner | 118.4 ns | 115.1 ns | -3.1% (-3.8% to -2.5%) |
| sd=5, 1,000 owners | 120.9 ns | 117.6 ns | -3.4% (-4.2% to -2.7%) |
| sd=50, no owner | 125.3 ns | 123.1 ns | -1.1% (-1.6% to -0.5%) |
| sd=50, 1,000 owners | 129.2 ns | 127.3 ns | -0.6% (-1.4% to +0.4%) |

Before knows no owners, so its orders have none in any row. `by-value` in the
files is the commit before, ae89bf4, whose functions copied the command: 1.8%
(0.8% to 3.2%) slower than before at sd=50 without owners.
