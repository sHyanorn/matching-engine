| Measure | Rounds | Before | After | After to before (95%) | Its range | Same to before (95%) | Its range | Verdict |
|---|---|---|---|---|---|---|---|---|
| Apply/sd=5 | 20 | 141 ns | 146 ns | +1.4% (-0.5% to +3.8%) | -25.0% to +20.7% | -0.3% (-3.1% to +2.3%) | -23.4% to +7.4% | no difference shows |
| Apply/sd=5/owners | 20 | 140 ns | 143 ns | +1.0% (+0.3% to +3.3%) | -13.0% to +27.6% | +1.0% (-1.5% to +3.2%) | -16.0% to +40.2% | no difference shows |
| Apply/sd=50 | 20 | 136 ns | 134 ns | -0.7% (-2.2% to +3.4%) | -6.9% to +33.6% | +1.5% (-1.9% to +4.0%) | -13.9% to +15.7% | no difference shows |
| Apply/sd=50/owners | 20 | 133 ns | 132 ns | +0.4% (-2.7% to +3.2%) | -17.4% to +36.1% | -0.4% (-3.4% to +3.6%) | -13.2% to +47.3% | no difference shows |
| PlaceOrder | 20 | 4.44e+03 ns | 4.91e+03 ns | +7.0% (+5.8% to +10.5%) | -3.4% to +17.4% | -0.2% (-3.1% to +1.8%) | -19.4% to +8.3% | slower |
| RestAndCancel/open=0 | 20 | 6.06e+03 ns | 6.41e+03 ns | +6.7% (+1.6% to +8.0%) | -4.0% to +15.8% | +1.2% (-1.7% to +3.5%) | -9.8% to +12.4% | slower |
| RestAndCancel/open=100000 | 20 | 1.08e+04 ns | 1.13e+04 ns | +4.6% (+2.7% to +7.4%) | -6.7% to +17.3% | +0.7% (-0.7% to +1.8%) | -16.3% to +13.2% | slower |
| order to trade push, p50 | 20 | 278 µs | 268 µs | -1.7% (-4.4% to +3.3%) | -8.3% to +13.6% | +0.2% (-3.3% to +4.3%) | -13.7% to +15.4% | no difference shows |
| order to trade push, p90 | 20 | 567 µs | 526 µs | -2.9% (-7.5% to +8.4%) | -19.6% to +21.8% | -1.0% (-4.9% to +9.0%) | -33.1% to +24.6% | no difference shows |
| order to trade push, p99 | 20 | 1.97e+03 µs | 1.84e+03 µs | -1.5% (-6.9% to +4.2%) | -15.1% to +18.3% | +1.7% (-5.6% to +9.5%) | -22.8% to +35.8% | no difference shows |
| order to trade push, p99.9 | 20 | 4.29e+03 µs | 3.87e+03 µs | -6.0% (-17.8% to +5.2%) | -45.5% to +58.2% | -1.6% (-8.5% to +15.1%) | -58.9% to +57.9% | no difference shows |

| Open orders | Change | Median | To a cancel and an order (95%) | Its range |
|---|---|---|---|---|
| 1 | kept | 2247 ns | -63.7% (-64.8% to -63.1%) | -67.3% to -60.8% |
| 1 | moved | 2802 ns | -54.7% (-56.0% to -53.4%) | -57.6% to -49.2% |
| 1 | cancel+order | 6372 ns |  |  |
| 100000 | kept | 5460 ns | -50.4% (-52.0% to -49.4%) | -58.1% to -47.2% |
| 100000 | moved | 7730 ns | -29.9% (-32.6% to -25.5%) | -40.1% to -21.1% |
| 100000 | cancel+order | 10999 ns |  |  |

Void rounds of the load test: none

| The core in one program | Links | Before | After | After to before (95%) | Its range | Same to before (95%) | Its range | Verdict |
|---|---|---|---|---|---|---|---|---|
| sd=5 | 20 | 89.5 ns | 91.1 ns | +1.4% (+0.8% to +2.1%) | -1.4% to +4.6% | +0.4% (-0.1% to +0.8%) | -1.4% to +2.1% | slower |
| sd=50 | 20 | 100.3 ns | 101.2 ns | +0.6% (+0.1% to +1.2%) | -1.8% to +2.7% | +0.1% (-0.4% to +0.5%) | -1.4% to +2.6% | slower |
