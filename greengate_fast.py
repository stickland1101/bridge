# ci-1: targeted diff -> affected packages; base cache shards; budget <3min estimate
def affected(changed_files, pkg_map):
    pkgs=set()
    for f in changed_files:
        for prefix,pkg in pkg_map.items():
            if f.startswith(prefix): pkgs.add(pkg)
    return sorted(pkgs)
def shards(pkgs, cached, shard_count=4):
    todo=[p for p in pkgs if p not in cached]  # base cache hit skips
    return [todo[i::shard_count] for i in range(shard_count) if todo[i::shard_count]]
def estimate_seconds(todo_count, per_pkg=20, parallelism=4):
    import math; return math.ceil(todo_count/parallelism)*per_pkg if todo_count else 0
