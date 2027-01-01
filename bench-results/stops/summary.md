| Load | Rounds | Before | Same to before | After to before | Parked to before | The line, 1.02 |
|---|---|---|---|---|---|---|
| core, sd=5 | 20 | 70.3 ns | 0.991 (0.979 to 1.006), 0.938 to 1.091 | 1.009 (1.000 to 1.018), 0.960 to 1.040 | 1.078 (1.065 to 1.091), 1.006 to 1.148 | parked over it |
| core, sd=50 | 20 | 80.7 ns | 0.994 (0.987 to 1.002), 0.968 to 1.047 | 1.001 (0.994 to 1.008), 0.976 to 1.033 | 1.033 (1.025 to 1.040), 1.007 to 1.068 | parked over it |
| PlaceOrder | 20 | 3.29 µs | 0.992 (0.960 to 1.049), 0.842 to 1.128 | 1.033 (0.988 to 1.130), 0.876 to 1.311 | 1.127 (1.107 to 1.168), 1.025 to 1.284 | after and parked over it |
| RestAndCancel/open=0 | 20 | 4.46 µs | 1.030 (0.988 to 1.050), 0.849 to 1.170 | 1.021 (0.968 to 1.072), 0.841 to 1.276 | 1.291 (1.245 to 1.335), 1.072 to 1.647 | after and parked over it |
| RestAndCancel/open=100000 | 20 | 10 µs | 0.991 (0.975 to 1.005), 0.895 to 1.064 | 1.069 (1.051 to 1.083), 0.967 to 1.128 | 1.165 (1.157 to 1.175), 1.069 to 1.307 | after and parked over it |
| PlaceOrder, one CPU | 20 | 2.04 µs | 0.999 (0.976 to 1.016), 0.924 to 1.090 | 1.022 (1.010 to 1.031), 0.958 to 1.066 | 1.203 (1.173 to 1.214), 1.130 to 1.393 | none |
| RestAndCancel/open=0, one CPU | 20 | 3.07 µs | 1.003 (0.997 to 1.011), 0.919 to 1.175 | 1.018 (1.000 to 1.027), 0.934 to 1.063 | 1.200 (1.173 to 1.224), 1.042 to 1.367 | none |
| RestAndCancel/open=100000, one CPU | 20 | 5.1 µs | 1.000 (0.981 to 1.009), 0.942 to 1.055 | 1.017 (1.004 to 1.042), 0.975 to 1.082 | 1.043 (1.023 to 1.074), 0.990 to 1.167 | none |
| load test, p50 from an order to the push of its trade | 20 | 200 µs | 0.994 (0.978 to 1.003), 0.927 to 1.030 | 0.997 (0.986 to 1.006), 0.919 to 1.035 | 1.001 (0.984 to 1.006), 0.957 to 1.027 | held |

Void rounds of the load test: none

| The cause: benchmark | CPUs | After to before | Wide to before | Narrow to after | Parked to after | Resting to before |
|---|---|---|---|---|---|---|
| PlaceOrder | 4 | 1.040 (0.978 to 1.098), 0.858 to 1.333 | 1.011 (0.925 to 1.044), 0.812 to 1.182 | 1.004 (0.897 to 1.046), 0.715 to 1.321 | 1.099 (1.007 to 1.194), 0.790 to 1.416 | 1.118 (1.051 to 1.198), 0.824 to 1.284 |
| RestAndCancel/open=0 | 4 | 1.010 (0.979 to 1.070), 0.754 to 1.253 | 0.975 (0.926 to 1.040), 0.732 to 1.217 | 0.975 (0.863 to 1.078), 0.757 to 1.294 | 1.278 (1.160 to 1.348), 0.935 to 1.692 | 1.361 (1.248 to 1.455), 1.096 to 1.561 |
| RestAndCancel/open=100000 | 4 | 1.083 (1.046 to 1.144), 0.924 to 1.290 | 1.020 (0.980 to 1.079), 0.903 to 1.164 | 0.974 (0.898 to 1.027), 0.851 to 1.103 | 1.093 (1.067 to 1.130), 1.002 to 1.213 | 1.097 (1.024 to 1.120), 0.838 to 1.296 |
| PlaceOrder | 1 | 1.008 (0.998 to 1.026), 0.861 to 1.050 | 1.010 (0.993 to 1.032), 0.855 to 1.085 | 0.992 (0.979 to 1.011), 0.902 to 1.039 | 1.190 (1.162 to 1.221), 1.008 to 1.325 | 1.204 (1.180 to 1.246), 1.038 to 1.374 |
| RestAndCancel/open=0 | 1 | 0.996 (0.975 to 1.019), 0.946 to 1.095 | 1.006 (0.988 to 1.026), 0.938 to 1.189 | 0.992 (0.980 to 1.005), 0.908 to 1.074 | 1.188 (1.163 to 1.206), 1.092 to 1.383 | 1.265 (1.229 to 1.293), 1.163 to 1.448 |
| RestAndCancel/open=100000 | 1 | 1.018 (0.997 to 1.052), 0.918 to 1.133 | 0.993 (0.980 to 1.027), 0.855 to 1.141 | 1.010 (0.957 to 1.040), 0.896 to 1.117 | 1.017 (0.975 to 1.047), 0.905 to 1.107 | 0.981 (0.947 to 1.011), 0.858 to 1.055 |
| PlaceOrder | 1, no collector | 1.014 (0.975 to 1.027), 0.917 to 1.166 | 1.010 (0.981 to 1.018), 0.886 to 1.175 | 1.001 (0.974 to 1.028), 0.847 to 1.203 | 1.052 (1.038 to 1.090), 0.907 to 1.207 | 1.089 (1.049 to 1.110), 0.924 to 1.349 |
| RestAndCancel/open=0 | 1, no collector | 0.991 (0.973 to 1.013), 0.860 to 1.071 | 0.990 (0.976 to 1.016), 0.835 to 1.102 | 1.009 (0.985 to 1.027), 0.955 to 1.106 | 1.105 (1.091 to 1.153), 1.035 to 1.255 | 1.175 (1.146 to 1.180), 1.013 to 1.365 |
| RestAndCancel/open=100000 | 1, no collector | 1.019 (0.989 to 1.033), 0.815 to 1.122 | 0.990 (0.943 to 1.035), 0.750 to 1.106 | 0.988 (0.967 to 1.012), 0.872 to 1.138 | 1.003 (0.978 to 1.065), 0.922 to 1.186 | 0.990 (0.962 to 1.026), 0.837 to 1.137 |

| From an order to the push of its trade, without a line | Before | Parked | Same to before | After to before | Parked to before | Rounds in which parked was slower |
|---|---|---|---|---|---|---|
| p99 | 1.50 ms | 1.56 ms | 0.999 (0.991 to 1.004), 0.967 to 1.050 | 0.994 (0.983 to 1.005), 0.972 to 1.015 | 1.041 (1.016 to 1.059), 1.008 to 1.088 | 20 of 20 |
| p99.9 | 2.30 ms | 5.21 ms | 0.964 (0.932 to 1.028), 0.808 to 1.220 | 1.043 (0.956 to 1.105), 0.849 to 1.296 | 2.207 (2.088 to 2.398), 1.544 to 2.856 | 20 of 20 |

| Stop orders that one trade reaches | They | Runs | The symbol is held up for | Range |
|---|---|---|---|---|
| 10,000 | rest | 20 | 4 ms | 3 to 7 ms |
| 10,000 | trade, one order each | 20 | 9 ms | 8 to 12 ms |
| 100,000 | rest | 20 | 85 ms | 66 to 128 ms |
| 100,000 | trade, one order each | 20 | 132 ms | 122 to 167 ms |
