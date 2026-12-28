## PostgreSQL performance

End-to-end measurements on PostgreSQL 17.12 (local Docker, Apple M1 Pro,
Go 1.27.5). All five use pgx v5.14.1 through `database/sql`. Each cell is
the median of five runs with rotating execution order. The main run uses the default pgx statement cache.
Serial timings include
SQL construction, database execution and scanning. Lower is better for latency.

| Operation · µs/op ↓ | **GCORM** | GORM | Bun | sqlx | Handwritten SQL |
|:---|---:|---:|---:|---:|---:|
| Primary key | 177 | 176 | 357 | 148 | 153 |
| Unique text key | 175 | 180 | 507 | 184 | 179 |
| Ordered page, 10 rows | 194 | 221 | 533 | 206 | 225 |
| Ordered page, 100 rows | 228 | 307 | 592 | 283 | 271 |
| Ordered page, 1,000 rows | 620 | 990 | 945 | 767 | 669 |
| 128 distinct IDs | 303 | 357 | 682 | 294 | 278 |
| COUNT, 1,000 matches | 246 | 246 | 224 | 248 | 248 |
| COUNT + SUM, 100 groups | 452 | 432 | 374 | 436 | 412 |
| Eager load, 100 parents + 1,000 children | 1,176 | 1,643 | 1,272 | 1,133 | 1,008 |
| Insert one | 1,272 | 1,178 | 1,532 | 1,207 | 1,132 |
| Update one by ID | 1,116 | 1,192 | 1,595 | 1,168 | 1,159 |
| Upsert, existing ID | 1,273 | 1,241 | 1,652 | 1,225 | 1,120 |
| Delete one by ID | 1,194 | 1,074 | 1,597 | 1,197 | 1,180 |
| Transaction, read + update | 1,837 | 1,892 | 2,194 | 1,787 | 1,769 |
| Insert 100 rows | 3,202 | 2,828 | 3,100 | 3,366 | 3,297 |
| Insert 1,000 rows | 15,494 | 16,058 | 14,960 | 15,980 | 15,588 |

| 8 workers · 80% reads / 20% upserts | **GCORM** | GORM | Bun | sqlx | Handwritten SQL |
|:---|---:|---:|---:|---:|---:|
| Throughput (ops/s) ↑ | 13,215 | 12,110 | 7,510 | 12,773 | 12,364 |
| P99 latency (ms) ↓ | 2.40 | 2.58 | 3.16 | 2.72 | 2.80 |

GCORM `057a9a2` · GORM v1.31.2 (default write transactions disabled) ·
Bun v1.3.0 · sqlx v1.4.0. The last two columns use handwritten SQL with
sqlx mapping and direct `Rows.Scan` respectively. Bun inlines values, which
affects pgx statement cache reuse. Results are specific to this driver and setup.

The fixture has 20,000 items and 2,000 owners. Eager loading uses two queries
in every implementation. Single-row writes return all four columns. Each bulk
insert uses one multi-row statement without `RETURNING` or `COPY`. The mixed
workload runs 2,000 calls per round on eight connections using distinct keys.
The main run uses no caller-side slice preallocation. Small differences can
fall within run-to-run variation.

## Go heap allocations

Approximate process-wide allocation deltas per completed operation, including the driver. These measure allocation traffic, not retained heap.

| Bytes/op ↓ | **GCORM** | GORM | Bun | sqlx | Handwritten SQL |
|:---|---:|---:|---:|---:|---:|
| Primary key | 1,108 | 3,852 | 6,607 | 1,293 | 1,069 |
| Unique text key | 1,221 | 3,852 | 6,492 | 1,293 | 1,069 |
| Ordered page, 10 rows | 2,365 | 6,690 | 8,653 | 3,989 | 3,045 |
| Ordered page, 100 rows | 12,091 | 27,562 | 25,506 | 26,434 | 19,010 |
| Ordered page, 1,000 rows | 142,564 | 278,563 | 161,267 | 214,426 | 142,202 |
| 128 distinct IDs | 49,423 | 66,635 | 30,497 | 37,764 | 28,340 |
| COUNT, 1,000 matches | 968 | 3,376 | 1,696 | 888 | 808 |
| COUNT + SUM, 100 groups | 92,664 | 19,736 | 15,360 | 12,680 | 7,680 |
| Eager load, 100 parents + 1,000 children | 257,737 | 316,294 | 226,529 | 256,201 | 176,680 |
| Insert one | 1,480 | 4,551 | 6,397 | 1,520 | 1,296 |
| Update one by ID | 1,392 | 4,511 | 6,519 | 1,354 | 1,130 |
| Upsert, existing ID | 1,690 | 5,270 | 6,517 | 1,539 | 1,315 |
| Delete one by ID | 1,296 | 3,815 | 6,344 | 1,290 | 1,066 |
| Transaction, read + update | 3,414 | 10,935 | 13,919 | 3,523 | 2,999 |
| Insert 100 rows | 95,328 | 102,860 | 9,435 | 109,449 | 89,032 |
| Insert 1,000 rows | 1,079,817 | 1,181,637 | 181,991 | 1,251,131 | 1,016,945 |
| Mixed, 8 workers | 1,210 | 4,132 | 6,624 | 1,333 | 1,108 |

| Allocations/op ↓ | **GCORM** | GORM | Bun | sqlx | Handwritten SQL |
|:---|---:|---:|---:|---:|---:|
| Primary key | 31 | 62 | 41 | 33 | 29 |
| Unique text key | 30 | 61 | 41 | 32 | 28 |
| Ordered page, 10 rows | 86 | 177 | 93 | 109 | 86 |
| Ordered page, 100 rows | 595 | 1,228 | 523 | 801 | 598 |
| Ordered page, 1,000 rows | 5,145 | 11,183 | 4,339 | 7,154 | 5,151 |
| 128 distinct IDs | 1,155 | 1,981 | 658 | 1,282 | 1,023 |
| COUNT, 1,000 matches | 20 | 43 | 25 | 19 | 16 |
| COUNT + SUM, 100 groups | 1,000 | 640 | 211 | 305 | 102 |
| Eager load, 100 parents + 1,000 children | 4,425 | 14,040 | 9,145 | 6,629 | 4,424 |
| Insert one | 31 | 59 | 38 | 32 | 28 |
| Update one by ID | 31 | 65 | 43 | 32 | 28 |
| Upsert, existing ID | 35 | 70 | 39 | 35 | 31 |
| Delete one by ID | 31 | 59 | 41 | 32 | 28 |
| Transaction, read + update | 80 | 154 | 102 | 82 | 72 |
| Insert 100 rows | 445 | 1,010 | 10 | 408 | 443 |
| Insert 1,000 rows | 4,632 | 10,770 | 19 | 3,871 | 4,630 |
| Mixed, 8 workers | 30 | 62 | 41 | 31 | 27 |

## Run-to-run variation

Ranges are minimum and maximum round means for serial operations. The last row shows throughput.

| Range · µs/op unless noted | **GCORM** | GORM | Bun | sqlx | Handwritten SQL |
|:---|---:|---:|---:|---:|---:|
| Primary key | 143–194 | 130–186 | 317–440 | 140–180 | 151–198 |
| Unique text key | 156–191 | 156–182 | 471–545 | 156–193 | 160–199 |
| Ordered page, 10 rows | 179–219 | 204–235 | 510–672 | 183–217 | 191–230 |
| Ordered page, 100 rows | 207–259 | 284–333 | 566–683 | 256–301 | 236–284 |
| Ordered page, 1,000 rows | 591–677 | 969–1,079 | 874–1,029 | 739–891 | 636–715 |
| 128 distinct IDs | 298–330 | 354–391 | 648–752 | 288–342 | 269–279 |
| COUNT, 1,000 matches | 245–257 | 241–260 | 219–232 | 245–259 | 247–256 |
| COUNT + SUM, 100 groups | 410–462 | 398–487 | 355–415 | 422–527 | 366–427 |
| Eager load, 100 parents + 1,000 children | 1,021–3,262 | 1,594–1,831 | 1,145–1,356 | 1,061–1,167 | 965–1,046 |
| Insert one | 1,137–1,639 | 1,143–1,296 | 1,373–1,784 | 1,029–1,422 | 1,111–1,215 |
| Update one by ID | 1,080–1,422 | 952–1,333 | 1,527–1,671 | 1,034–1,404 | 1,053–1,194 |
| Upsert, existing ID | 1,102–1,548 | 1,119–4,736 | 1,506–1,787 | 1,065–1,489 | 1,051–1,291 |
| Delete one by ID | 1,102–2,140 | 1,050–1,203 | 1,259–1,940 | 1,124–1,216 | 1,021–1,555 |
| Transaction, read + update | 1,648–2,211 | 1,880–1,986 | 2,007–2,676 | 1,711–1,901 | 1,495–1,887 |
| Insert 100 rows | 2,690–3,972 | 2,727–4,112 | 2,949–3,702 | 2,533–3,957 | 2,898–4,304 |
| Insert 1,000 rows | 15,032–19,037 | 15,457–16,654 | 14,024–15,164 | 15,334–16,335 | 14,198–16,254 |
| Mixed, 8 workers (ops/s) | 11,567–13,260 | 11,346–12,738 | 7,299–7,977 | 12,024–13,257 | 11,558–12,972 |

## Driver sensitivity check

Same read workload, pgx `default_query_exec_mode=exec` instead of the default statement cache. Separate run.

| Operation · µs/op ↓ | **GCORM** | GORM | Bun | sqlx | Handwritten SQL |
|:---|---:|---:|---:|---:|---:|
| Primary key | 204 | 214 | 208 | 199 | 200 |
| Unique text key | 211 | 207 | 209 | 212 | 209 |
| Ordered page, 100 rows | 265 | 312 | 270 | 282 | 268 |

## Caller-side preallocation check

GORM, Bun, sqlx and handwritten SQL start with a slice sized to the expected number of results. The SQL baseline also reuses scan destinations. The GCORM API manages its own result capacity. This is a separate run using default pgx settings.

| Operation · µs/op ↓ | **GCORM** | GORM | Bun | sqlx | Handwritten SQL |
|:---|---:|---:|---:|---:|---:|
| Ordered page, 10 rows | 191 | 215 | 541 | 214 | 199 |
| Ordered page, 100 rows | 233 | 293 | 591 | 271 | 250 |
| Ordered page, 1,000 rows | 641 | 1,022 | 990 | 763 | 659 |
| 128 distinct IDs | 304 | 359 | 701 | 300 | 291 |

| Bytes/op ↓ | **GCORM** | GORM | Bun | sqlx | Handwritten SQL |
|:---|---:|---:|---:|---:|---:|
| Ordered page, 10 rows | 2,365 | 6,186 | 7,757 | 3,093 | 2,149 |
| Ordered page, 100 rows | 12,091 | 24,850 | 17,666 | 18,594 | 11,170 |
| Ordered page, 1,000 rows | 142,564 | 210,279 | 112,467 | 165,626 | 93,402 |
| 128 distinct IDs | 49,423 | 56,996 | 23,937 | 31,204 | 21,780 |
