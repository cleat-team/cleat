"""Parity fixture (cleat#4549): a dataclass, a list and a defaulted parameter."""

from dataclasses import dataclass

from cleat_sdk.entry import cleat_entry
from cleat_sdk.host_calls import HostCalls


@dataclass
class Address:
    street: str
    city: str


@cleat_entry("PlaceOrder")
def place_order(
    h: HostCalls, user_id: str, cart: list[int], address: Address, priority: int = 1
) -> str:
    return "{}"
