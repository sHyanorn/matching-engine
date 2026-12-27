| Measure | Rounds | Before | After | After to before (95%) | Its range | Same to before (95%) | Its range | Verdict |
|---|---|---|---|---|---|---|---|---|
| Apply/sd=5 | 20 | 116 ns | 123 ns | +3.1% (-2.8% to +9.3%) | -9.9% to +43.7% | +0.7% (-3.1% to +1.8%) | -16.2% to +12.0% | no difference shows |
| Apply/sd=5/owners | 20 | 121 ns | 121 ns | +2.7% (-6.6% to +6.5%) | -28.3% to +41.8% | -1.6% (-8.0% to +0.7%) | -29.5% to +5.0% | no difference shows |
| Apply/sd=50 | 20 | 114 ns | 114 ns | -0.0% (-4.1% to +5.6%) | -33.2% to +47.5% | -1.5% (-5.2% to +1.0%) | -33.2% to +14.2% | no difference shows |
| Apply/sd=50/owners | 20 | 111 ns | 111 ns | -0.7% (-3.2% to +2.3%) | -22.5% to +56.0% | -1.5% (-3.4% to -0.1%) | -17.4% to +12.6% | no difference shows |
| PlaceOrder | 20 | 4.01e+03 ns | 3.87e+03 ns | -2.7% (-4.2% to -0.6%) | -13.3% to +5.8% | -0.9% (-5.2% to +1.2%) | -11.4% to +18.7% | no difference shows |
| RestAndCancel/open=0 | 20 | 5.5e+03 ns | 5.16e+03 ns | -7.1% (-8.4% to -3.9%) | -14.2% to +9.8% | -4.4% (-6.6% to -1.5%) | -15.1% to +9.2% | faster |
| RestAndCancel/open=100000 | 20 | 9.37e+03 ns | 9.36e+03 ns | -1.0% (-2.8% to +0.2%) | -11.6% to +8.1% | +2.8% (+1.0% to +5.7%) | -9.7% to +9.0% | no difference shows |
| order to trade push, p50 | 20 | 236 µs | 231 µs | -1.9% (-3.1% to +1.0%) | -5.3% to +5.6% | -0.2% (-4.1% to +2.3%) | -12.0% to +11.0% | no difference shows |
| order to trade push, p90 | 20 | 411 µs | 415 µs | +0.4% (-1.2% to +3.8%) | -5.3% to +5.6% | -0.1% (-0.9% to +2.3%) | -6.5% to +17.1% | no difference shows |
| order to trade push, p99 | 20 | 1.54e+03 µs | 1.52e+03 µs | -1.4% (-2.2% to +0.5%) | -7.9% to +7.9% | +0.9% (-1.2% to +2.6%) | -5.3% to +19.0% | no difference shows |
| order to trade push, p99.9 | 20 | 2.85e+03 µs | 2.7e+03 µs | -3.5% (-11.4% to +1.5%) | -44.0% to +46.7% | +10.7% (-4.9% to +40.2%) | -49.7% to +142.8% | no difference shows |

| Open orders | Change | Median | To a cancel and an order (95%) | Its range |
|---|---|---|---|---|
| 1 | kept | 1884 ns | -63.0% (-64.2% to -61.9%) | -67.2% to -57.1% |
| 1 | moved | 2338 ns | -54.5% (-56.1% to -53.1%) | -58.4% to -44.6% |
| 1 | cancel+order | 4984 ns |  |  |
| 100000 | kept | 4452 ns | -52.3% (-53.9% to -48.4%) | -60.1% to -44.6% |
| 100000 | moved | 6290 ns | -30.6% (-33.5% to -27.6%) | -41.2% to -17.7% |
| 100000 | cancel+order | 9249 ns |  |  |

Void rounds of the load test: none

| The core in one program | Links | Before | After | After to before (95%) | Its range | Same to before (95%) | Its range | Verdict |
|---|---|---|---|---|---|---|---|---|
| sd=5 | 20 | 74.2 ns | 74.0 ns | +0.9% (+0.4% to +1.4%) | -0.8% to +3.4% | -0.0% (-0.4% to +0.4%) | -1.8% to +1.6% | slower |
| sd=50 | 20 | 83.5 ns | 83.5 ns | +0.5% (-0.1% to +1.1%) | -2.0% to +3.1% | +0.1% (-0.2% to +0.5%) | -1.2% to +2.4% | no difference shows |
