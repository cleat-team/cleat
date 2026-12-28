import time

from cleat_sdk import HostCalls, cleat_entry


@cleat_entry("sleep_and_time")
def sleep_and_time(h: HostCalls, input: str) -> str:
    time.sleep(1)
    started = time.time()
    return str(started)
