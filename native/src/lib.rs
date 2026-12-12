//! Tick's in-process NSH surface. Go manages Win32 input and window lifetimes.
//! A frame is an immutable list of drawing operations, never executable code.
use nsh_core::{
    WindowsBackdrop,
    canvas::{CanvasGradient, CanvasTextBaseline},
    prelude::*,
};
use nsh_platform_windows::{
    AppOptions, AppView, Root,
    windows::Win32::{
        Foundation::HWND,
        System::Ole::{OleInitialize, OleUninitialize},
    },
};
use serde::Deserialize;
use std::{cell::RefCell, collections::HashMap, rc::Rc};

#[derive(Deserialize, PartialEq)]
#[serde(tag = "kind", rename_all = "lowercase")]
enum Op {
    Box {
        color: u32,
        rect: [f32; 4],
        radius: f32,
        alpha: Option<f32>,
        width: Option<f32>,
    },
    Glow {
        color: u32,
        rect: [f32; 4],
        x: f32,
        y: f32,
        radius: f32,
        alpha: f32,
    },
    Text {
        color: u32,
        x: f32,
        y: f32,
        font: String,
        text: String,
    },
    Path {
        color: u32,
        width: f32,
        path: String,
    },
    Clip {
        rect: [f32; 4],
    },
    Restore,
}

fn area([x, y, w, h]: [f32; 4]) -> Bounds<Points> {
    bounds(point(px(x), px(y)), size(px(w), px(h)))
}

fn draw(ops: &[Op]) -> Painter {
    let mut p = Painter::new().text_baseline(CanvasTextBaseline::Middle);
    for op in ops {
        p = match op {
            Op::Box {
                color,
                rect,
                radius,
                alpha,
                width,
            } => {
                let tint = rgb(*color).opacity(alpha.unwrap_or(1.0));
                let shape = p.begin_path().round_rect(area(*rect), px(*radius));
                match width {
                    Some(w) => shape.stroke_color(tint).line_width(*w).stroke(),
                    None => shape.fill_color(tint).fill(),
                }
            }
            Op::Glow {
                color,
                rect,
                x,
                y,
                radius,
                alpha,
            } => {
                let center = point(px(*x), px(*y));
                let light = CanvasGradient::radial(center, px(0.0), center, px(*radius))
                    .add_color_stop(percentage(0.0), rgb(*color).opacity(*alpha))
                    .add_color_stop(percentage(1.0), rgb(*color).opacity(0.0));
                p.fill_style(light).begin_path().rect(area(*rect)).fill()
            }
            Op::Text {
                color,
                x,
                y,
                font,
                text,
            } => p.fill_color(rgb(*color)).font(font).fill_text(text, *x, *y),
            Op::Path { color, width, path } => p
                .stroke_color(rgb(*color))
                .line_width(*width)
                .stroke_svg(path),
            Op::Clip { rect } => p.save().begin_path().rect(area(*rect)).clip(),
            Op::Restore => p.restore(),
        };
    }
    p
}

#[component]
fn TickSurface() -> impl IntoElement {
    drawing_surface()
}

// The NSH host backdrop brush occupies the lower composition layer. It
// samples behind non-activating windows even when DWM paints inactive
// system Acrylic as a flat colour. The foreground is still one Canvas.
#[component]
fn GlassSurface() -> impl IntoElement {
    view()
        .flex_1()
        .windows_backdrop(WindowsBackdrop::default())
        .child(drawing_surface())
}

fn drawing_surface() -> impl IntoElement {
    let scene = signal(Vec::<Op>::new());
    on_host_event("frame", move |data| match Vec::<Op>::deserialize(data) {
        Ok(ops) => scene.set(ops),
        Err(error) => eprintln!("Tick NSH: invalid frame: {error}"),
    });
    canvas(move || scene.with(|ops| draw(ops))).flex_1()
}

thread_local! {
    // AppView is thread-affine. Only the Go window's locked OS thread enters here.
    static VIEWS: RefCell<HashMap<usize, Rc<AppView>>> = RefCell::default();
}

#[unsafe(no_mangle)]
extern "system" fn tick_mount(parent: usize) -> usize {
    if unsafe { OleInitialize(None) }.is_err() {
        return 0;
    }
    let options = AppOptions {
        app_id: "RY.Tick".into(),
        // NSH 0.9 composes transparent surfaces only for top-level AppViews.
        transparent: parent == 0,
        skip_taskbar: parent == 0,
        title: "Tick".into(),
        ..Default::default()
    };
    let Ok(view) = AppView::new((parent != 0).then_some(HWND(parent as _)), options) else {
        unsafe { OleUninitialize() };
        return 0;
    };
    let key = view.hwnd().0 as usize;
    if parent == 0 {
        view.load(Root::of::<GlassSurface>().into());
    } else {
        view.load(Root::of::<TickSurface>().into());
    }
    VIEWS.with_borrow_mut(|views| views.insert(key, view));
    key
}

/// The Go buffer is borrowed only during this synchronous call. NSH's engine
/// receives an owned value so no Go memory is retained by the render thread.
#[unsafe(no_mangle)]
unsafe extern "system" fn tick_frame(key: usize, ptr: *const u8, len: usize) -> usize {
    let bytes = unsafe { std::slice::from_raw_parts(ptr, len) };
    let Ok(data) = serde_json::from_slice(bytes) else {
        return 0;
    };
    VIEWS.with_borrow(|views| {
        usize::from(
            views
                .get(&key)
                .is_some_and(|view| view.host().send("frame", data).is_ok()),
        )
    })
}

#[unsafe(no_mangle)]
extern "system" fn tick_unmount(key: usize) {
    if let Some(view) = VIEWS.with_borrow_mut(|views| views.remove(&key)) {
        view.stop();
        drop(view);
        unsafe { OleUninitialize() };
    }
}
