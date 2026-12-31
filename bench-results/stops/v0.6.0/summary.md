| Load | Rounds | Before | Same to before | After to before | Parked to before | The line, 1.02 |
|---|---|---|---|---|---|---|
| core, sd=5 | 20 | 93.5 ns | 0.978 (0.973 to 0.983), 0.956 to 1.002 | 1.009 (1.001 to 1.017), 0.980 to 1.039 | 1.080 (1.071 to 1.090), 1.047 to 1.126 | parked over it |
| core, sd=50 | 20 | 99.2 ns | 0.988 (0.983 to 0.993), 0.970 to 1.009 | 1.009 (1.003 to 1.016), 0.974 to 1.039 | 1.038 (1.032 to 1.045), 1.005 to 1.058 | parked over it |
| PlaceOrder | 20 | 5.06 µs | 0.973 (0.944 to 1.001), 0.843 to 1.231 | 0.991 (0.956 to 1.016), 0.877 to 1.112 | 1.050 (1.021 to 1.065), 0.896 to 1.200 | parked over it |
| RestAndCancel/open=0 | 20 | 6.77 µs | 1.007 (0.957 to 1.026), 0.832 to 1.371 | 1.019 (0.968 to 1.075), 0.888 to 1.220 | 1.207 (1.135 to 1.257), 0.982 to 1.402 | parked over it |
| RestAndCancel/open=100000 | 20 | 11.4 µs | 0.993 (0.962 to 1.041), 0.882 to 1.145 | 1.029 (0.980 to 1.051), 0.945 to 1.166 | 1.042 (1.013 to 1.067), 0.889 to 1.247 | after and parked over it |
| PlaceOrder, one CPU | 20 | 2.94 µs | 0.982 (0.969 to 1.020), 0.886 to 1.076 | 1.007 (0.985 to 1.018), 0.914 to 1.096 | 1.170 (1.139 to 1.249), 1.053 to 1.386 | none |
| RestAndCancel/open=0, one CPU | 20 | 4.29 µs | 1.011 (0.944 to 1.039), 0.880 to 1.168 | 1.011 (0.965 to 1.039), 0.863 to 1.119 | 1.216 (1.172 to 1.266), 0.997 to 1.437 | none |
| RestAndCancel/open=100000, one CPU | 20 | 7.18 µs | 1.017 (0.963 to 1.037), 0.827 to 1.077 | 1.001 (0.960 to 1.063), 0.883 to 1.111 | 1.022 (0.986 to 1.048), 0.870 to 1.160 | none |
| load test, p50 from an order to the push of its trade | 20 | 281 µs | 0.992 (0.943 to 1.038), 0.771 to 1.104 | 0.971 (0.957 to 0.996), 0.815 to 1.056 | 0.993 (0.974 to 1.022), 0.880 to 1.054 | held |

Void rounds of the load test: none
