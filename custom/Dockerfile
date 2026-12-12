FROM rockchin/langbot:v4.12.2@sha256:ed496f73d234b3e0fb3324293d6eaf658e6506a690cc61f9ec9544267c038df2
RUN echo "ac799b15b2310025c0a4367600a4fcccf2279553a5a526fa1bdac926d1498817  /app/src/langbot/pkg/platform/sources/wechatpad.py" | sha256sum -c -
COPY src/langbot/pkg/platform/sources/wechatpad.py /app/src/langbot/pkg/platform/sources/wechatpad.py
RUN python -m py_compile /app/src/langbot/pkg/platform/sources/wechatpad.py
