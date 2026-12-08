# Cleat Python SDK — WASM compilation Makefile
#
# Builds Python workflow files to WASM components using componentize-py,
# then stamps cleat.metadata custom sections via scripts/stamp_metadata.py.
#
# Prerequisites:
#   pip install componentize-py==0.25.1   (the one CI tests; python-sdk/componentize-py-requirements.txt)
#   pip install -e python-sdk/
#
# Expected componentize-py version: 0.25.1
# Check with: componentize-py --version

# Paths
WIT_DIR    := wit/
WORLD      := cleat-workflow
SDK_ROOT   := $(CURDIR)
EXAMPLES   := examples
OUT_DIR    := dist
PYTHONPATH := $(SDK_ROOT):$(PYTHONPATH)

# Version stamping variables (override on command line or in environment).
# Example:
#   make wasm WORKFLOW_NAME=PlaceOrder WORKFLOW_VERSION=3 PLUGIN_DEPS='{"llm":">=1.2.0"}'
WORKFLOW_NAME            ?= unknown
WORKFLOW_VERSION         ?= 0
MIN_COMPATIBLE_VERSION   ?= 1
ABI_VERSION              ?= 1
PLUGIN_DEPS              ?= {}
CHILD_BINDING_POLICY     ?=

# Example workflow files and their output names
EXAMPLE_WORKFLOWS := \
	hello_workflow \
	child_workflow \
	saga_workflow \
	update_handler_workflow \
	durable_call_workflow

# Individual WASM targets for each example
WASM_FILES := $(addprefix $(OUT_DIR)/, $(addsuffix .wasm, $(EXAMPLE_WORKFLOWS)))

# Stamped WASM targets (post-processed with metadata)
STAMPED_FILES := $(addsuffix .stamped, $(WASM_FILES))

.PHONY: all wasm stamped test test-wasm lint typecheck coverage build-dist publish clean help

all: stamped

# ------------------------------------------------------------------
# wasm — compile all example workflows to WASM
# ------------------------------------------------------------------
wasm: $(WASM_FILES)
	@echo "All workflows compiled successfully."
	@ls -lh $(OUT_DIR)/*.wasm

# ------------------------------------------------------------------
# stamped — compile and stamp all example workflows
# ------------------------------------------------------------------
stamped: $(STAMPED_FILES)
	@echo "All workflows compiled and stamped successfully."
	@ls -lh $(OUT_DIR)/*.stamped

# Pattern rule: compile a single Python workflow to WASM
$(OUT_DIR)/%.wasm: $(EXAMPLES)/%.py pyproject.toml $(WIT_DIR)/cleat.wit
	@mkdir -p $(OUT_DIR)
	PYTHONPATH=$(PYTHONPATH) componentize-py \
		-d $(WIT_DIR) \
		-w $(WORLD) \
		componentize $* \
		-p $(SDK_ROOT) -p $(EXAMPLES) \
		-o $@
	@echo "Compiled $< -> $@"

# Pattern rule: stamp metadata onto a compiled WASM
$(OUT_DIR)/%.wasm.stamped: $(OUT_DIR)/%.wasm
	PYTHONPATH=$(PYTHONPATH) python scripts/stamp_metadata.py $< \
		--name "$(WORKFLOW_NAME)" \
		--version $(WORKFLOW_VERSION) \
		--min-version $(MIN_COMPATIBLE_VERSION) \
		--abi-version $(ABI_VERSION) \
		--plugin-deps '$(PLUGIN_DEPS)' \
		--output $@
	@echo "Stamped $< -> $@"

# Convenience: compile + stamp a single workflow, producing the final .wasm
$(OUT_DIR)/%.stamped.wasm: $(OUT_DIR)/%.wasm
	PYTHONPATH=$(PYTHONPATH) python scripts/stamp_metadata.py $< \
		--name "$(WORKFLOW_NAME)" \
		--version $(WORKFLOW_VERSION) \
		--min-version $(MIN_COMPATIBLE_VERSION) \
		--abi-version $(ABI_VERSION) \
		--plugin-deps '$(PLUGIN_DEPS)' \
		--output $@
	@echo "Stamped $< -> $@"

# ------------------------------------------------------------------
# test — run the full Python test suite
# ------------------------------------------------------------------
test:
	PYTHONPATH=$(PYTHONPATH) python -m pytest tests/ -v

# ------------------------------------------------------------------
# typecheck — mypy over cleat_sdk and the update-handler fixture (cleat#4671)
typecheck:
	python scripts/check_types.py

# lint — run ruff linting on the SDK and tests
# ------------------------------------------------------------------
lint:
	python -m ruff check cleat_sdk/ tests/

# ------------------------------------------------------------------
# coverage — run tests with coverage reporting
# ------------------------------------------------------------------
coverage:
	PYTHONPATH=$(PYTHONPATH) python -m pytest tests/ --cov=cleat_sdk --cov-report=term --cov-report=html:coverage_html

# ------------------------------------------------------------------
# build-dist — build source and wheel distributions
# ------------------------------------------------------------------
build-dist:
	python -m build

# ------------------------------------------------------------------
# publish — publish to PyPI (requires twine and credentials)
# ------------------------------------------------------------------
publish: build-dist
	twine upload dist/*

# ------------------------------------------------------------------
# test-wasm — compile workflow(s) and run WASM-specific tests
# ------------------------------------------------------------------
test-wasm: wasm
	@echo "Running WASM-specific tests..."
	-PYTHONPATH=$(PYTHONPATH) python -m pytest tests/ -v -k "wasm" --tb=short
	@echo "Test-wasm complete."

# ------------------------------------------------------------------
# clean — remove all WASM build artifacts
# ------------------------------------------------------------------
clean:
	rm -rf $(OUT_DIR)/
	rm -f *.wasm
	rm -f *.stamped
	@echo "Cleaned all WASM artifacts."

# ------------------------------------------------------------------
# help — show available targets
# ------------------------------------------------------------------
help:
	@echo "Cleat Python SDK Makefile"
	@echo ""
	@echo "Targets:"
	@echo "  test        Run the full Python test suite (pytest)"
	@echo "  lint        Run ruff linting on SDK and tests"
	@echo "  typecheck   mypy over cleat_sdk + the JsonText fixture"
	@echo "  coverage    Run tests with HTML coverage report"
	@echo "  build-dist  Build source and wheel distributions"
	@echo "  publish     Publish to PyPI (requires twine)"
	@echo "  wasm        Compile all example workflows to WASM"
	@echo "  stamped     Compile and stamp metadata onto all workflows"
	@echo "  test-wasm   Compile and run WASM-specific tests"
	@echo "  clean       Remove all WASM artifacts"
	@echo ""
	@echo "Version stamping variables (set on command line):"
	@echo "  WORKFLOW_NAME=PlaceOrder"
	@echo "  WORKFLOW_VERSION=3"
	@echo "  MIN_COMPATIBLE_VERSION=1"
	@echo "  ABI_VERSION=1"
	@echo "  PLUGIN_DEPS='{"llm":">=1.2.0"}'"
	@echo ""
	@echo "Prerequisites:"
	@echo "  pip install componentize-py==0.25.1"
	@echo "  pip install -e ."
	@echo ""
	@echo "Expected componentize-py version: 0.25.1"
