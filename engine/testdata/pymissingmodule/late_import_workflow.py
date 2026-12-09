"""cleat#4356: a workflow whose function body imports a stdlib module the
component build never saw. The build succeeds; the run fails with
ModuleNotFoundError, which the host annotates with a build-time hint.
colorsys is chosen because it is not in cleat_sdk/_stdlib_preload.py."""
from cleat_sdk import HostCalls, cleat_entry


@cleat_entry("late_import")
def late_import(h: HostCalls) -> dict:
    import colorsys  # deliberately late: not imported at build time

    return {"rgb": colorsys.hsv_to_rgb(0.5, 0.5, 0.5)}
