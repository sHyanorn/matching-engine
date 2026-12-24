# When `syncfs` says yes and the data is lost

One `syncfs` of the data directory in place of the fsyncs of all symbols was planned and turned down on 2026-12-24. It can return success for data that is not on the disk, and beside a program that writes hard it takes longer than the fsyncs. Each file's own fsync has neither problem.

## What it does not report

From the kernel's sources ([`fs/sync.c`](https://git.kernel.org/pub/scm/linux/kernel/git/stable/linux.git/tree/fs/sync.c?h=v5.17), `fs/ext4/super.c`, `fs/ext4/inode.c`, `fs/overlayfs/super.c`), read at the versions named:

| Where | What `syncfs` returns success for |
|---|---|
| Below 5.8 | Failed writes of a file's data |
| Below 5.17, but not in 5.10.230 and 5.15.170 | Every error of the file system's own `sync_fs`, as a failed commit of the journal |
| ext4 below 6.15, once an error has made it read-only | Everything not yet written |
| ext4 from 6.5 to 6.12, once its disk is gone | Everything not yet written. 6.13 reports it, 6.12.y did not on 2026-12-24 |
| ext4, in 5.17 and 6.18 | Data it finds no block for |
| overlayfs, in 5.17 and 6.18 | Failed writes of a file's data |

An error is also reported once only. A log that waits for the next `syncfs` can have lost its data in the one that failed, so the next one has to count as failed too.

## Seen: ext4 finds no block

[`syncfs-loss.sh`](syncfs-loss.sh) damages the block bitmap of a small ext4 and appends 100 KB to a file there. On Linux 6.18.44:

```text
write     returned <nil>; 102400 of 102400 bytes can be read back; errors_count 0
syncfs    returned <nil>; 0 of 102400 bytes can be read back; errors_count 1
syncfs    returned <nil>; 0 of 102400 bytes can be read back; errors_count 1
fsync     returned sync .../log: no space left on device; 0 of 102400 bytes can be read back; errors_count 1
```

The kernel logs `This should not happen!! Data will be lost`. With `errors=remount-ro` in place of the default `errors=continue`, `syncfs` returned an error.

```bash
# in a Go module that requires golang.org/x/sys
cp syncfs-loss.go.txt main.go && go build -o syncfs-loss . && sudo ./syncfs-loss.sh ./syncfs-loss
```

## How long it takes

[`bursts.go.txt`](bursts.go.txt) appends 200 bytes to each of N files and puts them on the disk, by 32 fsyncs at a time or by one `syncfs` and the fsync of a file without changes. Median, ms, on the ext4 of [`README.md`](README.md):

| Files | fsyncs | `syncfs` |
|---|---|---|
| 1 | 0.71 | 0.76 |
| 8 | 0.80 | 0.82 |
| 16 | 1.07 | 0.88 |
| 100 | 2.95 | 1.89 |
| 1,000 | 18.4 | 9.5 |
| 32, while `dd` rewrites 2 GB again and again | 103 | 1,524 |
| 1,000, while it does | 144 | 1,283 |

The last two rows are 10 and 9 bursts, the others 69 to 438. `syncfs` also writes what the other program has left in memory.
