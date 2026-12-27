| Load | Rounds | Before | Same to before | After to before | Parked to before | The line, 1.02 |
|---|---|---|---|---|---|---|
| core, sd=5 | 20 | 70.3 ns | 0.991 (0.979 to 1.006), 0.938 to 1.091 | 1.009 (1.000 to 1.018), 0.960 to 1.040 | 1.078 (1.065 to 1.091), 1.006 to 1.148 | parked over it |
| core, sd=50 | 20 | 80.7 ns | 0.994 (0.987 to 1.002), 0.968 to 1.047 | 1.001 (0.994 to 1.008), 0.976 to 1.033 | 1.033 (1.025 to 1.040), 1.007 to 1.068 | parked over it |
| PlaceOrder | 20 | 3.29 µs | 0.992 (0.960 to 1.049), 0.842 to 1.128 | 1.033 (0.988 to 1.130), 0.876 to 1.311 | 1.127 (1.107 to 1.168), 1.025 to 1.284 | after and parked over it |
| RestAndCancel/open=0 | 20 | 4.46 µs | 1.030 (0.988 to 1.050), 0.849 to 1.170 | 1.021 (0.968 to 1.072), 0.841 to 1.276 | 1.291 (1.245 to 1.335), 1.072 to 1.647 | after and parked over it |
| RestAndCancel/open=100000 | 20 | 10 µs | 0.991 (0.975 to 1.005), 0.895 to 1.064 | 1.069 (1.051 to 1.083), 0.967 to 1.128 | 1.165 (1.157 to 1.175), 1.069 to 1.307 | after and parked over it |
| PlaceOrder, one CPU | 20 | 2.04 µs | 0.999 (0.976 to 1.016), 0.924 to 1.090 | 1.022 (1.010 to 1.031), 0.958 to 1.066 | 1.203 (1.173 to 1.214), 1.130 to 1.393 | after and parked over it |
| RestAndCancel/open=0, one CPU | 20 | 3.07 µs | 1.003 (0.997 to 1.011), 0.919 to 1.175 | 1.018 (1.000 to 1.027), 0.934 to 1.063 | 1.200 (1.173 to 1.224), 1.042 to 1.367 | parked over it |
| RestAndCancel/open=100000, one CPU | 20 | 5.1 µs | 1.000 (0.981 to 1.009), 0.942 to 1.055 | 1.017 (1.004 to 1.042), 0.975 to 1.082 | 1.043 (1.023 to 1.074), 0.990 to 1.167 | parked over it |
| load test, p50 from an order to the push of its trade | 20 | 200 µs | 0.994 (0.978 to 1.003), 0.927 to 1.030 | 0.997 (0.986 to 1.006), 0.919 to 1.035 | 1.001 (0.984 to 1.006), 0.957 to 1.027 | held |

Void rounds of the load test: none

| Stop orders that one trade reaches | They | Runs | The symbol is held up for | Range |
|---|---|---|---|---|
| 10,000 | rest | 20 | 4 ms | 3 to 7 ms |
| 10,000 | trade, one order each | 20 | 9 ms | 8 to 12 ms |
| 100,000 | rest | 20 | 85 ms | 66 to 128 ms |
| 100,000 | trade, one order each | 20 | 132 ms | 122 to 167 ms |
