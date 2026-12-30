import time
from cleat_sdk import HostCalls, cleat_entry


@cleat_entry
def workflow(h: HostCalls) -> None:
    _ = time.monotonic()
