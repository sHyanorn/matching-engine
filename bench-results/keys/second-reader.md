# What a second reader measured

They attacked the reload of keys and `docs/tls` with programs of their own, which are not in this repository. These are their figures as they gave them.

On commit caafd10, before the corrections of [D145](../../docs/DECISIONS.md):

- A removed key got nothing after the answer in 840 rounds with about 3.07 million answers, nor in 500 rounds and 180,000 aimed requests on an engine with pauses. What it could do all the same is in the [README](README.md#what-a-removed-key-can-still-do-d145).
- None of 85,210 reloads made a request with a good key fail. After 10,000 reloads and 15,000 connections the engine was back at 16 goroutines.
- nginx was restarted 12 times and killed 68 times under about 286,000 requests: no order was done twice, and none that was answered with 200 was lost. 2 of 383 amends that got a 502 had been done.

On commit 9854519, after them:

| What | Result |
|---|---|
| Orders placed after the answer that a break canceled | 0 of 8,118 in 2,706 rounds, and 0 in 629 rounds with pauses |
| Orders of the new key while a client left 70 or 110 answers unread | All stayed |
| 100 reloads at once with a key of the operator's that is removed | A later file came into effect in 0 of 60 rounds |
| Orders of the removed key left open after a break, if it sent orders over OE1 at the same time | At most 3, in 6 of 50 rounds. The operator's cancel took them |
| A reload while a client does not read its answer over HTTP | Up to 5.0 s. Requests with good keys went on |
| Events that a closed OE1 connection could still read | For up to 117 ms after the answer, on 16 sessions. None was of a command from after it |
| nginx after the engine was stopped and started | Refused for up to 1.59 s longer, 9 times |
