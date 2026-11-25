# Test data

`obs-nvenc-8s.flv` is the first 8.2 seconds of a capture made with a portable
OBS Studio 33.0.3 (NVIDIA NVENC HEVC, 2560x1440 at 60 fps, 9000 kbps, two AAC
audio tracks) streaming OBS's own colour-bar test pattern to a local recorder,
cut with `lsr-dev trim`. It contains no personal data: the picture is colour
bars and a counter, the audio is a test tone.

It exists because the fallback generator's strongest tests need the exact
parameter sets and structure of a real NVENC stream. Tests that use it
(`internal/fallbackgen`, `internal/clipgen`) skip themselves if it is missing.
