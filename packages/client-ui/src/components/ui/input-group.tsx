import { cva, type VariantProps } from "class-variance-authority";
import * as React from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { cn, someDirectChild } from "@/lib/utils";

function InputGroup({
  className,
  children,
  ...props
}: React.ComponentProps<"div">) {
  // 原 has-[>…] 整組改渲染時探測（:has 地板退場，見 lib/utils）：附加元件
  // 的 data-align 決定根的對齊變體；控制元件種類落 data-control 供附加元件
  // 的 group-data 讀取；aria-invalid 決定錯誤態。
  const [focusRing, setFocusRing] = React.useState(false);
  let alignInlineStart = false;
  let alignInlineEnd = false;
  let alignBlockStart = false;
  let alignBlockEnd = false;
  let control: "input" | "textarea" | undefined;
  let invalid = false;
  React.Children.forEach(children, (child) => {
    if (!React.isValidElement(child)) return;
    const childProps = child.props as Record<string, unknown>;
    const align = (childProps["data-align"] ?? childProps["align"]) as
      | string
      | undefined;
    if (align === "inline-start") alignInlineStart = true;
    else if (align === "inline-end") alignInlineEnd = true;
    else if (align === "block-start") alignBlockStart = true;
    else if (align === "block-end") alignBlockEnd = true;
    if (child.type === InputGroupTextarea || child.type === "textarea")
      control = "textarea";
    else if (child.type === InputGroupInput || child.type === "input")
      control ??= "input";
    if (
      childProps["aria-invalid"] === true ||
      childProps["aria-invalid"] === "true"
    )
      invalid = true;
  });

  return (
    <div
      data-slot="input-group"
      data-control={control}
      role="group"
      className={cn(
        "group/input-group relative flex w-full items-center rounded-control border border-control-border bg-inset transition-colors outline-none",
        "h-10 min-w-0 max-md:min-h-11 xl:h-11",

        // Variants based on alignment.
        control === "textarea" && "h-auto",
        alignInlineStart && "[&>input]:ps-2",
        alignInlineEnd && "[&>input]:pe-2",
        alignBlockStart && "h-auto flex-col [&>input]:pb-3",
        alignBlockEnd && "h-auto flex-col [&>input]:pt-3",

        // Focus state: the ring tracks the control's :focus-visible (set in
        // onFocusCapture below), not mere focus-within — a mouse click into
        // the input must not light the group up.
        focusRing && "border-ring outline-2 outline-offset-3 outline-ring",

        // Error state.
        invalid && "border-destructive ring-destructive/25",

        className,
      )}
      {...props}
      onFocusCapture={(event) => {
        const target = event.target as HTMLElement;
        if (target.dataset.slot === "input-group-control") {
          setFocusRing(target.matches(":focus-visible"));
        }
      }}
      onBlurCapture={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget as Node | null)) {
          setFocusRing(false);
        }
      }}
    >
      {children}
    </div>
  );
}

const inputGroupAddonVariants = cva(
  "flex h-auto cursor-text items-center justify-center gap-2 py-1.5 text-sm font-medium text-muted-foreground select-none group-data-[disabled=true]/input-group:opacity-50 [&>kbd]:rounded-[calc(var(--radius)-5px)] [&>svg:not([class*='size-'])]:size-4",
  {
    variants: {
      align: {
        "inline-start": "order-first ps-3",
        "inline-end": "order-last pe-3",
        // 原 group-has-[>input]：組內控制元件是 input（非 textarea）時收窄
        // 上下距，改讀 InputGroup 落的 data-control。
        "block-start":
          "order-first w-full justify-start px-3 pt-3 group-data-[control=input]/input-group:pt-2.5 [.border-b]:pb-3",
        "block-end":
          "order-last w-full justify-start px-3 pb-3 group-data-[control=input]/input-group:pb-2.5 [.border-t]:pt-3",
      },
    },
    defaultVariants: {
      align: "inline-start",
    },
  },
);

function InputGroupAddon({
  className,
  align = "inline-start",
  children,
  ...props
}: React.ComponentProps<"div"> & VariantProps<typeof inputGroupAddonVariants>) {
  // 原 has-[>button] / has-[>kbd] 的負邊距：直接子元素是按鈕或 kbd 時把
  // 那一側的間距收回，改渲染時探測。
  const hasButton = someDirectChild(
    children,
    (element) =>
      element.type === "button" ||
      element.type === Button ||
      element.type === InputGroupButton ||
      (element.props as Record<string, unknown>)["data-slot"] === "button",
  );
  const hasKbd = someDirectChild(children, (element) => element.type === "kbd");
  return (
    <div
      role="group"
      data-slot="input-group-addon"
      data-align={align}
      className={cn(
        inputGroupAddonVariants({ align }),
        align === "inline-start" && hasButton && "ms-[-0.45rem]",
        align === "inline-start" && hasKbd && "ms-[-0.35rem]",
        align === "inline-end" && hasButton && "me-[-0.45rem]",
        align === "inline-end" && hasKbd && "me-[-0.35rem]",
        className,
      )}
      onClick={(e) => {
        if ((e.target as HTMLElement).closest("button")) {
          return;
        }
        e.currentTarget.parentElement?.querySelector("input")?.focus();
      }}
      {...props}
    >
      {children}
    </div>
  );
}

const inputGroupButtonVariants = cva(
  "flex items-center gap-2 text-sm shadow-none",
  {
    variants: {
      size: {
        // 原 has-[>svg]:px-* 與基礎值相同（無效規則），隨 :has 退場一併刪。
        xs: "h-6 gap-1 rounded-[calc(var(--radius)-5px)] px-2 [&>svg:not([class*='size-'])]:size-3.5",
        sm: "h-8 gap-1.5 rounded-md px-2.5",
        "icon-xs": "size-6 rounded-[calc(var(--radius)-5px)] p-0",
        "icon-sm": "size-8 p-0",
      },
    },
    defaultVariants: {
      size: "xs",
    },
  },
);

function InputGroupButton({
  className,
  type = "button",
  variant = "ghost",
  size = "xs",
  ...props
}: Omit<React.ComponentProps<typeof Button>, "size"> &
  VariantProps<typeof inputGroupButtonVariants>) {
  return (
    <Button
      type={type}
      data-size={size}
      variant={variant}
      className={cn(inputGroupButtonVariants({ size }), className)}
      {...props}
    />
  );
}

function InputGroupText({ className, ...props }: React.ComponentProps<"span">) {
  return (
    <span
      className={cn(
        "flex items-center gap-2 text-sm text-muted-foreground [&_svg]:pointer-events-none [&_svg:not([class*='size-'])]:size-4",
        className,
      )}
      {...props}
    />
  );
}

function InputGroupInput({
  className,
  ...props
}: React.ComponentProps<"input">) {
  return (
    <Input
      data-slot="input-group-control"
      className={cn(
        "flex-1 rounded-none border-0 bg-transparent shadow-none focus-visible:ring-0",
        className,
      )}
      {...props}
    />
  );
}

function InputGroupTextarea({
  className,
  ...props
}: React.ComponentProps<"textarea">) {
  return (
    <Textarea
      data-slot="input-group-control"
      className={cn(
        "flex-1 resize-none rounded-none border-0 bg-transparent py-3 shadow-none focus-visible:ring-0",
        className,
      )}
      {...props}
    />
  );
}

export {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupText,
  InputGroupInput,
  InputGroupTextarea,
};
