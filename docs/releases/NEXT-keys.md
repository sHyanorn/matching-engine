Accounts and keys change while the engine runs, and keys and orders can cross the network through TLS.

## Keys without a restart

The operator changes the keys file and asks the engine to read it again:

```bash
curl -s -X POST localhost:8081/v1/operator/reload-keys -H "Authorization: Bearer $(cat keys/operator.key)"
```

```json
{ "keys": 3, "added": 1, "removed": 1, "accounts_without_key": [] }
```

- **A new account or a new key** works from then on.
- **A removed key** gets `401` from then on. Its streams and its OE1 connections are closed. An order that is still on its way over HTTP is refused, and one over OE1 that was in the queue is done. [A leaked key](https://github.com/sHyanorn/matching-engine/blob/main/docs/REFERENCE.md#a-leaked-key) is dead after three commands.
- **All others** notice nothing. Their connections stay.
- **A file with a mistake** changes nothing, and the answer says what is wrong and in which line, if it is in one.

This is a route of the operator's port. **An engine that runs without `-operator-addr` needs one more restart to open it.** Do that now, and not on the day a key leaks. [The API](https://github.com/sHyanorn/matching-engine/blob/main/docs/API.md#post-v1operatorreload-keys) has the details.

## TLS

nginx in front of the engine does it, for HTTP, the streams and the binary protocol. A compose file and an `nginx.conf` are ready to use, and [the reference](https://github.com/sHyanorn/matching-engine/blob/main/docs/REFERENCE.md#tls) has the commands from an empty directory on. An order over HTTP takes about 112 µs longer through it, and one over the binary protocol 66 µs. The engine itself has no TLS, and without nginx it starts and runs as before.

## What clients can meet

A client whose key stays in the file meets none of this.

- A stream whose key was removed is closed with code 1008 and the reason `key removed`. If it had asked for its orders to be canceled on a break, they are.
- An OE1 connection whose key was removed is closed. A `Login` with that key gets `bad_key`. With another key of the account the session can be resumed for 60 s.
- `matching_engine_ws_disconnects_total` has the new `reason` `key_removed`.

An account without a key keeps its open orders and stop orders, and they can still trade. Every reload names all accounts of which that is so, and the log of a start warns of them. For this a reload reads each symbol. The answer takes 0.01 ms longer with 1 symbol, 0.4 ms with 100 and 3.6 ms with 1,000 ([figures](https://github.com/sHyanorn/matching-engine/blob/main/bench-results/keys/README.md#what-a-reload-takes-to-name-the-accounts-without-a-key-d162)).

## Speed

The engine takes 2.4% more CPU time for an order over HTTP than before the keys could be read again (95%: 1.0% less to 4.2% more). That is above the 2% set as the limit before the measurement, and the cause is not known. The time to the answer shows no clear difference ([figures](https://github.com/sHyanorn/matching-engine/blob/main/bench-results/keys/README.md#what-an-order-costs-once-keys-can-be-read-again-d147)).

## Upgrading

The data directory stays as it is: nothing new is written to it, and v0.6.0 opens it again afterwards.

**If you come from an earlier version,** read [the notes of v0.6.0](https://github.com/sHyanorn/matching-engine/releases/tag/v0.6.0) and those between too. Their first start is one that no earlier version can follow, so copy the data directory first.
