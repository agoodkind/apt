# This Makefile configures go-makefile build and lint targets for the fetch-debs tool in agoodkind/apt.
BINARY := fetch-debs
CMD    := ./cmd/fetch-debs

GO_MK_MODULES := go-build.mk

include bootstrap.mk

.DEFAULT_GOAL := build
