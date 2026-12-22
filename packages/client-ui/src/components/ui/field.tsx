import { cva, type VariantProps } from "class-variance-authority";
import * as React from "react";

import { Label } from "@/components/ui/label";
import { Separator } from "@/components/ui/separator";
import { cn, hasDirectChild } from "@/lib/utils";

function FieldSet({
  className,
  children,
  ...props
}: React.ComponentProps<"fieldset">) {
  // 原先靠 :has 子元素選擇器在組別在場時收窄間距，改渲染時探測
  // （:has 地板退場，見 lib/utils 的 hasDirectChild）。
  const hasGroup =
    hasDirectChild(children, null, "checkbox-group") ||
    hasDirectChild(children, null, "radio-group");
  return (
    <fieldset
      data-slot="field-set"
      className={cn("flex flex-col gap-6", hasGroup && "gap-3", className)}
      {...props}
    >
      {children}
    </fieldset>
  );
}

function FieldLegend({
  className,
  variant = "legend",
  ...props
}: React.ComponentProps<"legend"> & { variant?: "legend" | "label" }) {
  return (
    <legend
      data-slot="field-legend"
      data-variant={variant}
      className={cn(
        "mb-3 font-medium",
        "data-[variant=legend]:text-base",
        "data-[variant=label]:text-sm",
        className,
      )}
      {...props}
    />
  );
}

function FieldGroup({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="field-group"
      className={cn(
        "group/field-group flex w-full flex-col gap-7 data-[slot=checkbox-group]:gap-3 [&>[data-slot=field-group]]:gap-4",
        className,
      )}
      {...props}
    />
  );
}

const fieldVariants = cva(
  "group/field flex w-full gap-3 data-[invalid=true]:text-destructive",
  {
    variants: {
      orientation: {
        vertical: ["flex-col [&>*]:w-full [&>.sr-only]:w-auto"],
        horizontal: [
          "flex-row items-center",
          "[&>[data-slot=field-label]]:flex-auto",
        ],
        // 原 responsive 走容器查詢（以 FieldGroup 為容器、28rem 閾值）：
        // 容器查詢同 :has 一起在 Chrome 96 地板退場，改 md 媒體查詢
        // （48rem 視口寬）；手機與桌面表單兩端行為一致，中間帶以視口為準。
        responsive: [
          "flex-col md:flex-row md:items-center [&>*]:w-full md:[&>*]:w-auto [&>.sr-only]:w-auto",
          "md:[&>[data-slot=field-label]]:flex-auto",
        ],
      },
    },
    defaultVariants: {
      orientation: "vertical",
    },
  },
);

function Field({
  className,
  orientation = "vertical",
  children,
  ...props
}: React.ComponentProps<"div"> & VariantProps<typeof fieldVariants>) {
  // 原 has-[>[data-slot=field-content]] 的兩條：直接子元素有 FieldContent
  // 時改頂端對齊，並給 checkbox/radio 補 1px 上距（responsive 版同理，
  // 斷點隨上方改成 md 媒體查詢）。
  const hasContent = hasDirectChild(children, FieldContent, "field-content");
  return (
    <div
      role="group"
      data-slot="field"
      data-orientation={orientation}
      className={cn(
        fieldVariants({ orientation }),
        hasContent &&
          orientation === "horizontal" &&
          "items-start [&>[role=checkbox],[role=radio]]:mt-px",
        hasContent &&
          orientation === "responsive" &&
          "md:items-start md:[&>[role=checkbox],[role=radio]]:mt-px",
        className,
      )}
      {...props}
    >
      {children}
    </div>
  );
}

function FieldContent({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="field-content"
      className={cn(
        "group/field-content flex flex-1 flex-col gap-1.5 leading-snug",
        className,
      )}
      {...props}
    />
  );
}

function FieldLabel({
  className,
  children,
  ...props
}: React.ComponentProps<typeof Label>) {
  // 原 has-[>[data-slot=field]] 整組：label 直接包住一個 Field 時改卡片式
  // （全寬、直排、圓角、邊框；Field 本人由下方 [&>*] 規則拿 p-4），改渲染
  // 時探測。原 has-data-[state=checked] 的選中高亮看的是後代的執行期狀態，
  // 無 :has 無法等價表達，且倉內沒有 label 包 Field 的用法，隨 :has 一併
  // 退場。
  const wrapsField = hasDirectChild(children, Field, "field");
  return (
    <Label
      data-slot="field-label"
      className={cn(
        "group/field-label peer/field-label flex w-fit gap-2 leading-snug group-data-[disabled=true]/field:opacity-50",
        wrapsField && "w-full flex-col rounded-md border",
        "[&>*]:data-[slot=field]:p-4",
        className,
      )}
      {...props}
    >
      {children}
    </Label>
  );
}

function FieldTitle({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="field-label"
      className={cn(
        "flex w-fit items-center gap-2 text-sm leading-snug font-medium group-data-[disabled=true]/field:opacity-50",
        className,
      )}
      {...props}
    />
  );
}

function FieldDescription({ className, ...props }: React.ComponentProps<"p">) {
  return (
    <p
      data-slot="field-description"
      className={cn(
        "text-sm leading-normal font-normal text-muted-foreground group-data-[orientation=horizontal]/field:text-balance",
        "last:mt-0 nth-last-2:-mt-1 [[data-variant=legend]+&]:-mt-1.5",
        "[&>a]:underline [&>a]:underline-offset-4 [&>a:hover]:text-brand-text",
        className,
      )}
      {...props}
    />
  );
}

function FieldSeparator({
  children,
  className,
  ...props
}: React.ComponentProps<"div"> & {
  children?: React.ReactNode;
}) {
  return (
    <div
      data-slot="field-separator"
      data-content={!!children}
      className={cn(
        "relative -my-2 h-5 text-sm group-data-[variant=outline]/field-group:-mb-2",
        className,
      )}
      {...props}
    >
      <Separator className="absolute inset-0 top-1/2" />
      {children && (
        <span
          className="relative mx-auto block w-fit bg-background px-2 text-muted-foreground"
          data-slot="field-separator-content"
        >
          {children}
        </span>
      )}
    </div>
  );
}

function FieldError({
  className,
  children,
  errors,
  ...props
}: React.ComponentProps<"div"> & {
  errors?: Array<{ message?: string } | undefined>;
}) {
  const content = React.useMemo(() => {
    if (children) {
      return children;
    }

    if (!errors?.length) {
      return null;
    }

    const uniqueErrors = [
      ...new Map(errors.map((error) => [error?.message, error])).values(),
    ];

    if (uniqueErrors?.length == 1) {
      return uniqueErrors[0]?.message;
    }

    return (
      <ul className="ms-4 flex list-disc flex-col gap-1">
        {uniqueErrors.map(
          (error, index) =>
            error?.message && <li key={index}>{error.message}</li>,
        )}
      </ul>
    );
  }, [children, errors]);

  if (!content) {
    return null;
  }

  return (
    <div
      role="alert"
      data-slot="field-error"
      className={cn("text-sm font-normal text-destructive", className)}
      {...props}
    >
      {content}
    </div>
  );
}

export {
  Field,
  FieldLabel,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLegend,
  FieldSeparator,
  FieldSet,
  FieldContent,
  FieldTitle,
};
