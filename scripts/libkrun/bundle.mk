# Use the pinned Makefile's feature flags and embedded Linux init compiler.
.PHONY: sbxr-staticlib
sbxr-staticlib: $(SYSROOT_TARGET)
	cargo rustc --locked --release -p libkrun $(FEATURE_FLAGS) --crate-type staticlib
