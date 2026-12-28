from cleat_sdk import HostCalls, cleat_entry


@cleat_entry("read_file")
def read_file(h: HostCalls, input: str) -> str:
    with open("config.txt") as f:
        return f.read()
