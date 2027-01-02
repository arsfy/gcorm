# Parse go test -benchmem output from the generated mock-driver clients.
# Allow small byte differences across Go versions but guard whole allocations.
function budget(name, allocs, bytes) {
    maxAllocs[name] = allocs
    maxBytes[name] = bytes
}

BEGIN {
    budget("GeneratedFindUnique",         13,   720)
    budget("GeneratedFindManyEquals",     16,  1008)
    budget("GeneratedFindMany100Rows",   215, 19712)
    budget("GeneratedCreateOne",          24,  1616)
    budget("GeneratedUpdateOneUnique",    17,  1352)
    budget("GeneratedUpdateMany",          6,   432)
    budget("GeneratedDeleteOneUnique",    15,  1008)
    budget("GeneratedUpsertOne",          23,  1808)
    budget("GeneratedGroupBy",            26,  1680)
    budget("GeneratedRawRead100/Raw",     17, 33280)
    budget("GeneratedRawRead100/RawRows", 213, 36368)
    budget("GeneratedJSONLists/Tags",      2,    64)
    budget("Optimized/Count1",            17,   880)
    budget("Optimized/Count40",           19,  4568)
    budget("Optimized/Exec4",              6,   616)
    budget("Diag/LinkTyped",               5,   200)
    budget("GeneratedTimeKey/Same",        0,     0)
    budget("GeneratedTimeKey/Reflect",     0,     0)
}

$1 ~ /^Benchmark/ {
    name = substr($1, 10)
    sub(/-[0-9]+$/, "", name)
    if (!(name in maxAllocs)) next
    if ($2 !~ /^[0-9]+$/ || $2 < 100 || $3 !~ /^[0-9]+([.][0-9]+)?$/ || $3 <= 0 || $4 != "ns/op" ||
        $5 !~ /^[0-9]+$/ || $6 != "B/op" || $7 !~ /^[0-9]+$/ || $8 != "allocs/op") {
        print "Invalid or insufficient benchmark sample:", $0
        failed = 1
        next
    }
    ns[name] = $3
    if ($7 > maxAllocs[name] || $5 > maxBytes[name]) {
        printf "%s: %d allocs/op, %d B/op exceed limits of %d allocs/op, %d B/op\n", name, $7, $5, maxAllocs[name], maxBytes[name]
        failed = 1
    }
}

END {
    for (name in maxAllocs) {
        if (!(name in ns)) {
            print "Missing generated benchmark:", name
            failed = 1
        }
    }
    # Compare within this run instead of imposing machine-specific ns/op.
    fast = ns["GeneratedTimeKey/Same"]
    control = ns["GeneratedTimeKey/Reflect"]
    if (fast && control && fast >= 0.7 * control) {
        print "Time key comparison too slow:", fast, "ns/op vs reflect.DeepEqual", control, "ns/op"
        failed = 1
    }
    exit failed
}
