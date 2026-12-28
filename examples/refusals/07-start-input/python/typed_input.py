from cleat_sdk import HostCalls, cleat_entry


@cleat_entry("place")
def place(h: HostCalls, order_id: str, quantity: int) -> str:
    return f"{order_id} x{quantity}"
