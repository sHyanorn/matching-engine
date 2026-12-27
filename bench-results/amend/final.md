| Measure | Rounds | Before | After | After to before (95%) | Its range | Same to before (95%) | Its range | Verdict |
|---|---|---|---|---|---|---|---|---|
| Apply/sd=5 | 20 | 139 ns | 138 ns | -0.0% (-2.2% to +2.5%) | -5.9% to +13.0% | +0.1% (-2.4% to +1.4%) | -17.6% to +4.8% | no difference shows |
| Apply/sd=5/owners | 20 | 137 ns | 139 ns | +1.9% (+0.2% to +2.8%) | -8.8% to +44.6% | +0.1% (-1.1% to +0.9%) | -8.9% to +10.3% | slower |
| Apply/sd=50 | 20 | 136 ns | 134 ns | +2.7% (-3.0% to +4.3%) | -17.1% to +44.1% | -2.0% (-4.5% to +0.3%) | -9.7% to +10.4% | no difference shows |
| Apply/sd=50/owners | 20 | 131 ns | 128 ns | -0.1% (-3.4% to +2.3%) | -19.7% to +53.0% | -0.6% (-2.5% to +1.0%) | -19.4% to +13.0% | no difference shows |
| PlaceOrder | 20 | 4.29e+03 ns | 4.55e+03 ns | +6.0% (+3.8% to +8.3%) | -1.9% to +18.8% | -0.5% (-1.2% to +2.3%) | -9.0% to +7.4% | slower |
| RestAndCancel/open=0 | 20 | 5.85e+03 ns | 6.12e+03 ns | +4.4% (+1.1% to +6.8%) | -6.6% to +13.5% | -2.2% (-4.5% to +0.8%) | -15.5% to +8.3% | slower |
| RestAndCancel/open=100000 | 20 | 1.02e+04 ns | 1.06e+04 ns | +4.0% (+2.3% to +5.3%) | -1.9% to +13.5% | +0.3% (-0.8% to +1.2%) | -6.4% to +5.6% | slower |
| PlaceOrder, one CPU | 20 | 2.8e+03 ns | 2.74e+03 ns | -2.7% (-4.3% to +0.4%) | -8.6% to +11.7% | +1.3% (-2.1% to +3.1%) | -6.0% to +6.5% | no difference shows |
| RestAndCancel/open=0, one CPU | 20 | 3.94e+03 ns | 3.99e+03 ns | +0.9% (-2.0% to +3.5%) | -5.0% to +10.4% | +0.2% (-1.4% to +1.1%) | -5.1% to +3.8% | no difference shows |
| RestAndCancel/open=100000, one CPU | 20 | 6.68e+03 ns | 6.74e+03 ns | +1.8% (+0.3% to +3.7%) | -6.2% to +6.8% | -0.7% (-1.8% to +2.2%) | -6.1% to +11.9% | no difference shows |
| order to trade push, p50 | 20 | 263 µs | 256 µs | -2.2% (-4.2% to -0.9%) | -9.5% to +8.5% | -1.5% (-2.3% to +0.8%) | -7.6% to +11.4% | no difference shows |
| order to trade push, p90 | 20 | 490 µs | 460 µs | -3.4% (-9.6% to -1.7%) | -25.8% to +22.0% | -3.9% (-8.0% to +1.1%) | -24.0% to +35.3% | no difference shows |
| order to trade push, p99 | 20 | 1.79e+03 µs | 1.71e+03 µs | -3.5% (-7.0% to +0.9%) | -14.1% to +15.9% | -4.1% (-7.1% to +1.0%) | -14.8% to +23.5% | no difference shows |
| order to trade push, p99.9 | 20 | 3.74e+03 µs | 3.45e+03 µs | -7.6% (-23.6% to +4.1%) | -53.9% to +19.2% | +4.9% (-2.1% to +23.1%) | -49.2% to +107.6% | no difference shows |

| Open orders | Change | Median | To a cancel and an order (95%) | Its range |
|---|---|---|---|---|
| 1 | kept | 2192 ns | -62.5% (-63.8% to -61.6%) | -66.0% to -58.7% |
| 1 | moved | 2716 ns | -52.9% (-54.6% to -51.8%) | -56.5% to -48.5% |
| 1 | cancel+order | 5896 ns |  |  |
| 100000 | kept | 5162 ns | -50.5% (-52.8% to -49.1%) | -58.5% to -47.0% |
| 100000 | moved | 7563 ns | -27.2% (-31.6% to -26.1%) | -37.2% to -22.7% |
| 100000 | cancel+order | 10404 ns |  |  |

Void rounds of the load test: none

| The core in one program | Links | Before | After | After to before (95%) | Its range | Same to before (95%) | Its range | Verdict |
|---|---|---|---|---|---|---|---|---|
| sd=5 | 20 | 84.2 ns | 85.3 ns | +0.9% (+0.4% to +1.4%) | -1.6% to +2.9% | +0.3% (-0.1% to +0.7%) | -1.7% to +1.9% | slower |
| sd=50 | 20 | 95.2 ns | 95.9 ns | +0.5% (-0.1% to +1.2%) | -2.7% to +2.9% | +0.1% (-0.4% to +0.6%) | -1.8% to +2.3% | no difference shows |
